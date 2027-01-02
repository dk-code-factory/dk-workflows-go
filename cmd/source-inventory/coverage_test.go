package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CI runs the referenced tests as part of the ordinary Go inventory. Check the
// links separately so that a renamed or deleted test cannot silently remove it.
func TestReviewedInventory(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	report, err := storage.Read(filepath.Join(root, "upstream", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(report["configuration_layout"], configlayout.Revision) || report["candidate"] != nil {
		t.Fatal("reviewed inventory requires the supported configuration layout")
	}
	coverage, err := storage.Read(filepath.Join(root, "upstream", "coverage.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"README.md", "FEATURES.md"} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil || !strings.Contains(string(b), value.String(report["commit"])) || !strings.Contains(string(b), value.String(report["version"])) {
			t.Errorf("%s differs from pinned source", file)
		}
	}
	tests := map[string]bool{}
	files, err := filepath.Glob(filepath.Join(root, "internal", "*", "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") && fn.Type.Params.NumFields() == 1 {
				tests["internal/"+filepath.Base(filepath.Dir(file))+"."+fn.Name.Name] = true
			}
		}
	}
	var sources strings.Builder
	seen := map[string]bool{}
	for _, group := range []string{"runtimeModules", "scriptModules", "skills"} {
		for _, raw := range value.List(report[group]) {
			item := value.Obj(raw)
			key := value.String(item["path"])
			if group == "skills" {
				key = value.String(item["skill"])
				dir := filepath.Join(root, "upstream", filepath.Dir(value.String(item["defaults"])))
				resource, err := tasks.Resource(dir)
				if err != nil || value.MustDigest(resource) != item["source_sha256"] {
					t.Errorf("%s bundled skill differs from inventory: %v", key, err)
				}
			}
			if key == "" || seen[key] {
				t.Fatalf("missing or duplicate identity %q", key)
			}
			seen[key] = true
			sources.WriteString(group + " " + key + " " + value.String(item["source_sha256"]) + "\n")
			if item["kind"] == "test" {
				if !value.Text(item["scope"]) || item["status"] != "reference" || !strings.Contains(key, "/tests/") {
					t.Errorf("invalid reference test %s", key)
				}
				continue
			}
			annotation := value.Obj(coverage[key])
			if !value.Text(annotation["scope"]) {
				t.Errorf("%s missing reviewed scope", key)
			}
			for _, field := range []string{"scope", "status", "issue", "acceptanceTests", "goImplementation"} {
				if !value.Equal(item[field], annotation[field]) {
					t.Errorf("%s stale %s", key, field)
				}
			}
			delete(coverage, key)
			switch item["status"] {
			case "reference":
				if group != "scriptModules" {
					t.Errorf("unexpected runtime exclusion %s", key)
				}
				continue
			case "partial", "verified":
				impl, refs := value.List(item["goImplementation"]), value.List(item["acceptanceTests"])
				if len(impl) == 0 || len(refs) == 0 {
					t.Errorf("%s missing code or tests", key)
				}
				for _, path := range impl {
					name := value.String(path)
					if _, err := os.Stat(filepath.Join(root, name)); err != nil || !filepath.IsLocal(name) || !strings.HasPrefix(name, "internal/") || strings.HasSuffix(name, "_test.go") {
						t.Errorf("%s invalid implementation %s", key, name)
					}
				}
				for _, name := range refs {
					if !tests[value.String(name)] {
						t.Errorf("%s missing test %s", key, name)
					}
				}
			default:
				t.Errorf("%s unknown coverage status", key)
			}
			if value.Int(item["issue"]) <= 0 {
				t.Errorf("%s missing follow-up issue", key)
			}
		}
	}
	// Review identity changes independently from the coverage annotations on a pin update.
	if value.Hash([]byte(sources.String())) != "b6c58bf2054dc1e96e72381dad004114b2284379a90f97b8ba86c0174f6b8b0a" {
		t.Error("source inventory changed, review the full pin before updating the digest")
	}
	if len(coverage) != 0 {
		t.Errorf("orphan coverage rows %v", coverage)
	}
}

func TestCandidateDropsReclassifiedCoverage(t *testing.T) {
	t.Parallel()
	old := value.Map{"source_sha256": "same", "kind": "test", "status": "reference"}
	row := value.Map{"source_sha256": "same", "kind": "runtime", "status": "pending"}
	if got := annotate("runtime/shared/test_evidence.py", row, old, nil, true); got["status"] != "pending" {
		t.Fatal(got)
	}
}

func TestDocumentedInventoryCounts(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	report, err := storage.Read(filepath.Join(root, "upstream", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	features, err := os.ReadFile(filepath.Join(root, "FEATURES.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := "\n" + string(features) + "\n"
	for group, label := range map[string]string{"runtimeModules": "Runtime and upstream tests", "scriptModules": "Script entry points", "skills": "Skill configurations"} {
		counts := map[string]int{}
		for _, raw := range value.List(report[group]) {
			counts[value.String(value.Obj(raw)["status"])]++
		}
		row := fmt.Sprintf("| %s | %d | %d | %d | %d |", label, counts["verified"], counts["partial"], counts["pending"], counts["reference"])
		if strings.Count(lines, "\n| "+label+" |") != 1 || !strings.Contains(lines, "\n"+row+"\n") {
			t.Errorf("FEATURES.md must contain %q", row)
		}
	}
}
