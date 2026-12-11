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
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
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
	coveragePath := flag.String("coverage", "", "reviewed partial-implementation annotations JSON")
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
	previous := map[string]value.Map{}
	for _, kind := range []string{"runtimeModules", "scriptModules"} {
		for _, raw := range value.List(report[kind]) {
			m := value.Obj(raw)
			previous[value.String(m["path"])] = m
		}
	}
	coverage := value.Map{}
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
			if strings.Contains(relative, "/tests/") || strings.HasPrefix(filepath.Base(path), "test_") {
				kind = "test"
			}
			m := value.Map{"path": relative, "symbols": names, "source_sha256": value.Hash(b), "kind": kind, "status": "pending"}
			if old := previous[relative]; old != nil && (!*candidate || old["source_sha256"] == m["source_sha256"]) {
				for _, key := range []string{"status", "goImplementation", "scope"} {
					if v, ok := old[key]; ok {
						m[key] = v
					}
				}
			}
			if kind == "test" {
				m["status"] = "reference"
			}
			if !*candidate {
				if annotation := value.Obj(coverage[relative]); annotation != nil {
					m = value.Merge(m, annotation)
				}
			}
			modules = append(modules, m)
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
		if old := oldSkills[identity]; old != nil && (!*candidate || old["source_sha256"] == m["source_sha256"]) {
			for _, key := range []string{"status", "goImplementation", "scope"} {
				if v, ok := old[key]; ok {
					m[key] = v
				}
			}
		}
		if !*candidate {
			if annotation := value.Obj(coverage[identity]); annotation != nil {
				m = value.Merge(m, annotation)
			}
		}
		skills = append(skills, m)
	}
	report["skills"] = skills
	if *candidate && commit != report["commit"] {
		report["supported_commit"] = report["commit"]
		report["commit"] = commit
		report["version"] = "unreviewed"
		report["candidate"] = true
	}
	report["inventory_method"] = "Go reads source bytes and top-level symbol names; status is reviewed separately and does not certify semantic parity"
	report["statusDefinitions"] = value.Map{"pending": "not ported or not verified", "partial": "only the described Go scope is implemented", "reference": "upstream test source used as a reference"}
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
