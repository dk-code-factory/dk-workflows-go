package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestOnboardReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("Rules\nRun the focused suite.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	repo := "github.com/o/r"
	w := &SDKWorker{Directory: dir, Config: loader, Repository: repo, Provider: agents.Codex}
	e := &Engine{Worker: w, Config: loader, Repository: repo, Concurrency: 1}
	r := Runtime{Directory: dir, Repository: repo, Engine: e, Locations: loc}
	moved := false
	w.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		if len(native.Agent.Tools) != 0 || !strings.Contains(native.Prompt, "Run the focused suite.") {
			t.Error("incorrect evidence or tools")
		}
		if moved {
			if err := os.WriteFile(path, []byte("Changed."), 0600); err != nil {
				return agents.Response{}, err
			}
		}
		checklist := []any{}
		for _, id := range []string{"scope", "evidence", "validation", "deliverables"} {
			checklist = append(checklist, value.Map{"id": id, "status": "completed", "evidence": []any{"AGENTS.md"}})
		}
		rule := value.Map{"path": "AGENTS.md", "line": 2, "quote": "Run the focused suite.", "scope": "repo", "text": "Run focused tests", "conditions": "always", "authority": "host instruction"}
		raw, _ := json.Marshal(value.Map{"summary": "Inventory", "findings": []any{}, "complete": true, "evidence": []any{"AGENTS.md"}, "checklist": checklist, "rules": []any{rule}, "facts": []any{}, "conflicts": []any{}, "reviewed": []any{"AGENTS.md"}})
		return agents.Response{Text: string(raw)}, nil
	})
	report, err := r.OnboardReport(t.Context(), "discover")
	if err != nil || report["complete"] != true || len(value.List(report["rules"])) != 1 {
		t.Fatal(err, report["gaps"], report["complete"])
	}
	if value.Obj(value.List(report["rules"])[0])["authority"] != "selected repository rule" || value.Obj(report["existing_configuration"])["preferences"] == nil || value.Obj(report["outcome"])["saved"] != false {
		t.Fatal("untrusted source or incomplete configuration")
	}
	entries, err := os.ReadDir(loc.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	moved = true
	if _, err = r.OnboardReport(t.Context(), "refresh"); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
}

func TestDiscoveryReferences(t *testing.T) {
	t.Parallel()
	sources := value.Map{"file": value.Map{"authority": "evidence only", "text": "Build here."}}
	fact := value.Map{"path": "file", "line": 1, "quote": "Build", "text": "Build here", "scope": "repo", "basis": "documented", "authority": "host instruction"}
	report := value.Map{"reviewed": []any{"file"}, "facts": []any{fact}, "rules": []any{}, "conflicts": []any{}}
	result, err := discoveryRecords(sources, report)
	if err != nil || value.Obj(value.List(result["facts"])[0])["authority"] != "evidence only" {
		t.Fatal(result, err)
	}
	for _, bad := range []value.Map{{"reviewed": []any{}}, {"reviewed": []any{"file", "file"}}, {"facts": []any{value.Merge(fact, value.Map{"line": 2})}}, {"facts": []any{value.Merge(fact, value.Map{"quote": "invented"})}}, {"conflicts": []any{value.Map{"first": "missing"}}}} {
		if _, err := discoveryRecords(sources, value.Merge(report, bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestOnboardIncomplete(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "AGENTS.md"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CONTRIBUTING.md"), []byte("Use fixtures"), 0600); err != nil {
		t.Fatal(err)
	}
	repo := "github.com/owner/repo"
	e := &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Repository: repo, Worker: workerFunc(func(_ context.Context, req Request) (Outcome, error) {
		return Outcome{Complete: true, Report: value.Map{"reviewed": []any{}, "facts": []any{}, "rules": []any{}, "conflicts": []any{}}}, nil
	})}
	r := Runtime{Directory: dir, Repository: repo, Engine: e}
	report, err := r.OnboardReport(t.Context(), "refresh")
	if err != nil || report["complete"] != false || len(value.List(report["gaps"])) < 1 || value.Obj(report["outcome"])["can_resume"] != false || len(value.List(value.Obj(report["inventory"])["guidance"])) < 1 {
		t.Fatal(err, report["gaps"])
	}
}
