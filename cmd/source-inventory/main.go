// source-inventory reads upstream contracts as data. It never runs upstream code.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	source := flag.String("source", "", "upstream checkout to inspect as data")
	candidate := flag.Bool("candidate", false, "report unreviewed contract changes without upgrading supported source")
	output := flag.String("output", "", "write report path; default stdout")
	coveragePath := flag.String("coverage", "", "reviewed implementation annotations JSON")
	flag.Parse()
	if *source == "" || flag.NArg() != 0 {
		return errors.New("usage: source-inventory --source CHECKOUT [--candidate] [--output FILE]")
	}
	b, err := workflows.Assets.ReadFile("upstream/inventory.json")
	if err != nil {
		return err
	}
	report, err := value.Object(b)
	if err != nil {
		return err
	}
	head, err := tasks.Git(context.Background(), *source, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(string(head))
	if !*candidate && commit != report["commit"] {
		return errors.New("source differs from supported commit; use --candidate for a compatibility report")
	}
	if !*candidate {
		changes, err := tasks.Git(context.Background(), *source, "status", "--porcelain", "--untracked-files=all", "--", ".codex-plugin/plugin.json", "runtime", "scripts", "codex/skills")
		if err != nil {
			return err
		}
		if len(changes) > 0 {
			return errors.New("pinned inventory requires a clean upstream checkout")
		}
	}
	layout, err := storage.Read(filepath.Join(*source, "runtime", "config_layout.json"))
	if err != nil {
		return err
	}
	if err = recordLayout(report, layout, *candidate); err != nil {
		return err
	}
	previous := map[string]value.Map{}
	for _, kind := range []string{"runtimeModules", "scriptModules"} {
		for _, raw := range value.List(report[kind]) {
			m := value.Obj(raw)
			if layoutChanged(report, m) {
				continue
			}
			previous[value.String(m["path"])] = m
		}
	}
	var coverage value.Map
	if *coveragePath != "" {
		coverage, err = storage.Read(*coveragePath)
		if err != nil {
			return err
		}
	}
	symbol := regexp.MustCompile(`(?m)^(?:async[ \t]+)?(?:def|class)[ \t]+([A-Za-z_][A-Za-z0-9_]*)`)
	for _, directory := range []string{"runtime", "scripts"} {
		modules := []any{}
		err = filepath.WalkDir(filepath.Join(*source, directory), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".py") {
				return nil
			}
			relative, err := filepath.Rel(*source, path)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			names := []any{}
			for _, match := range symbol.FindAllSubmatch(b, -1) {
				names = append(names, string(match[1]))
			}
			kind := "runtime"
			if directory == "scripts" {
				kind = "entrypoint"
			}
			// runtime/shared/test_evidence.py is a production report reader.
			if strings.Contains(relative, "/tests/") {
				kind = "test"
			}
			m := value.Map{"path": relative, "symbols": names, "source_sha256": value.Hash(b), "kind": kind, "status": "pending"}
			modules = append(modules, annotate(relative, m, previous[relative], coverage, *candidate))
			return nil
		})
		if err != nil {
			return err
		}
		sort.Slice(modules, func(i, j int) bool {
			return value.String(value.Obj(modules[i])["path"]) < value.String(value.Obj(modules[j])["path"])
		})
		key := "runtimeModules"
		if directory == "scripts" {
			key = "scriptModules"
		}
		report[key] = modules
	}
	oldSkills := map[string]value.Map{}
	for _, raw := range value.List(report["skills"]) {
		m := value.Obj(raw)
		if layoutChanged(report, m) {
			continue
		}
		oldSkills[value.String(m["skill"])] = m
	}
	entries, err := os.ReadDir(filepath.Join(*source, "codex", "skills"))
	if err != nil {
		return err
	}
	skills := []any{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		relative := filepath.Join("codex", "skills", entry.Name())
		if _, err := os.Stat(filepath.Join(*source, relative, "config.json")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		resource, err := tasks.Resource(filepath.Join(*source, relative))
		if err != nil {
			return err
		}
		identity := "dk-workflows:" + entry.Name()
		m := value.Map{"skill": identity, "defaults": filepath.ToSlash(filepath.Join(relative, "config.json")), "source_sha256": value.MustDigest(resource), "status": "pending"}
		skills = append(skills, annotate(identity, m, oldSkills[identity], coverage, *candidate))
	}
	report["skills"] = skills
	if !*candidate {
		manifest, err := os.ReadFile(filepath.Join(*source, ".codex-plugin", "plugin.json"))
		if err != nil {
			return err
		}
		plugin, err := value.Object(manifest)
		if err != nil || !value.Text(plugin["version"]) || plugin["version"] != report["version"] {
			return errors.New("upstream plugin version differs from the pinned inventory")
		}
	}
	if *candidate && commit != report["commit"] {
		report["supported_commit"] = report["commit"]
		report["commit"] = commit
		report["version"] = "unreviewed"
		report["candidate"] = true
	}
	report["inventory_method"] = "Go reads source bytes and top-level symbol names; status is reviewed separately and does not certify semantic parity"
	report["statusDefinitions"] = value.Map{"pending": "not ported or not verified", "partial": "only the described Go scope is implemented", "verified": "complete pinned behavior reviewed with passing executable acceptance tests", "reference": "upstream test or distribution-only tooling excluded from the Go runtime"}
	if *output != "" {
		b, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		return storage.Atomic(*output, append(b, '\n'))
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func annotate(key string, item, old, coverage value.Map, candidate bool) value.Map {
	// An explicit coverage file replaces prior annotations, even when empty.
	reuse := coverage == nil
	if candidate {
		// Candidate reports carry forward only unchanged, reviewed sources.
		reuse = old["source_sha256"] == item["source_sha256"] && old["kind"] == item["kind"]
	}
	if reuse {
		for _, field := range []string{"status", "goImplementation", "scope", "acceptanceTests", "issue"} {
			if v, ok := old[field]; ok {
				item[field] = v
			}
		}
	}
	if item["kind"] == "test" {
		item["status"] = "reference"
		item["scope"] = "Upstream test fixture or suite retained for behavioral comparison only."
	}
	if !candidate {
		if annotation := value.Obj(coverage[key]); annotation != nil {
			return value.Merge(item, annotation)
		}
	}
	return item
}

// Layout versions move independently of release numbers. A changed declaration
// must not silently carry forward the reviewed configuration coverage.
func recordLayout(report, layout value.Map, candidate bool) error {
	n, ok := layout["revision"].(json.Number)
	revision, err := strconv.Atoi(string(n))
	if !ok || err != nil || len(layout) != 1 || revision < 1 {
		return errors.New("invalid declared configuration layout")
	}
	if revision != configlayout.Revision {
		if !candidate {
			return errors.New("upstream configuration layout requires a reviewed migration")
		}
		report["supported_configuration_layout"] = configlayout.Revision
		report["candidate"] = true
	}
	report["configuration_layout"] = revision
	return nil
}

func layoutChanged(report, entry value.Map) bool {
	if report["supported_configuration_layout"] == nil {
		return false
	}
	for _, raw := range value.List(entry["goImplementation"]) {
		path := value.String(raw)
		if strings.HasPrefix(path, "internal/config/") || path == "internal/config" || strings.HasPrefix(path, "internal/configlayout/") || strings.HasPrefix(path, "internal/preferences/") {
			return true
		}
	}
	return false
}
