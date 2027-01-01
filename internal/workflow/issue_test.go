package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/issues"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIssueDraftController(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "test"}} {
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Directory: dir, Locations: loc, Repository: "github.com/o/r", API: decisionAPI(func(context.Context, string, string, value.Map) (any, error) {
		t.Fatal("unexpected GitHub call")
		return nil, nil
	}), Engine: &Engine{Config: config.Loader{Locations: loc}}}
	req := Request{ID: "issue", Invocation: config.Invocation{Skill: issues.Skill}, Inputs: value.Map{"issue_draft": value.Map{"injected": true}}}
	bound, err := r.beforeStageLeaf(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	source := value.Obj(bound.Inputs["issue_draft"])
	if source["injected"] != nil || !bound.hasControllerEvidence("issue_draft") || len(value.List(source["fallback_sections"])) != 2 {
		t.Fatal(source)
	}
	guide := value.String(source["field_conventions"])
	if value.Hash([]byte(guide)) != "d87500f5a8a8fa1eac3e852936475e8d36a87b1417379e640e45f6d1f06e9e5f" || !strings.Contains(bound.Invocation.Instructions, "issue_draft.field_conventions") {
		t.Fatal("missing pinned field guidance")
	}
	report := value.Map{"fields": value.Map{"title": "Lost update", "body": "A stale read hides the update."}}
	if bound.Validate(report) != nil || bound.Validate(value.Map{"fields": value.Map{"title": "Bad", "body": "<!-- fill -->"}}) == nil {
		t.Fatal("draft validation")
	}
	out, err := r.afterStageLeaf(ctx, bound, Outcome{Complete: true, Report: report})
	if err != nil || value.Obj(out.Report["issue_change"])["context"] != source["context"] {
		t.Fatal(out, err)
	}
	r.Engine.Repository = r.Repository
	r.Engine.Worker = workerFunc(func(ctx context.Context, req Request) (Outcome, error) {
		if value.Obj(req.Inputs["issue_draft"])["field_conventions"] != guide || !req.hasControllerEvidence("issue_draft") || req.Role != "issue-author" {
			t.Fatal("missing issue assignment", req.Role)
		}
		return complete(req, report), nil
	})
	r.Bind()
	executed, err := r.Engine.Execute(ctx, req)
	if err != nil || !executed.Complete || value.Obj(executed.Report["issue_change"])["context"] != source["context"] {
		t.Fatal(executed, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("changed guidance"), 0600); err != nil {
		t.Fatal(err)
	}
	stale, err := r.afterStageLeaf(ctx, bound, Outcome{Complete: true, Report: report})
	if err == nil && stale.Complete {
		t.Fatal("stale draft")
	}
}
