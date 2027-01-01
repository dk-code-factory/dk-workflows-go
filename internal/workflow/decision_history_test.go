package workflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPriorDecisionSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFinalizerProofFixture(t)
	r := f.runtime
	r.PR = value.String(f.worker.Store.Subject["pr"])
	const instruction = "Retain the public API. Keep private diagnostics out of reports."
	public := value.Map{"body": "Keep API?", "url": r.PR, "author_id": 7}
	sources := value.Map{"pr": public, "assignment": value.Map{"body": instruction}}
	report := value.Map{"complete": true, "findings": []any{}, "open_questions": []any{}, "evidence": []any{r.PR}, "decisions": []any{value.Map{"disposition": "settled", "choice": "A model paraphrase", "scope": "client", "sources": []any{value.Map{"source": "assignment", "quote": "Retain the public API."}, value.Map{"source": "pr", "quote": "Keep API?"}}}}}
	f.inspect = func(req Request, out value.Map) {
		for k, v := range report {
			out[k] = v
		}
	}
	m, err := plugin.New(ctx, r.Locations, func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		child := ciChild(Request{ID: id, policyRoot: id}, id+"/reconcile", "reviewer", "Reconcile.", value.Map{"discussion": value.Map{"pull": value.Map{"URL": r.PR}, "sources": sources}})
		out, err := r.Engine.execute(ctx, child, nil)
		return value.Obj(value.Clone(out)), err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	run, err := m.Start(ctx, plugin.Input{PR: r.PR, Directory: r.Directory, Skill: prDecisionSkill, Request: instruction})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(run["id"])
	status, err := m.Wait(ctx, id, 15*time.Second)
	if err != nil || status["state"] != "succeeded" {
		t.Fatal(status, err)
	}
	if got, err := plugin.DecisionInstruction(ctx, r.Locations, id, r.PR); err != nil || got != instruction {
		t.Fatal(got, err)
	}
	if got, err := plugin.DecisionInstruction(ctx, r.Locations, id, r.PR+"0"); err != nil || got != "" {
		t.Fatal(got, err)
	}
	store, err := tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	f.worker.Store = store
	for _, mode := range []string{"current", "body", "author", "same-run"} {
		current := value.Map{"pr": value.Clone(public), "assignment": value.Map{"body": "New instruction."}}
		req := Request{ID: tasks.ID()}
		switch mode {
		case "body":
			value.Obj(current["pr"])["body"] = "Changed"
		case "author":
			value.Obj(current["pr"])["author_id"] = 8
		case "same-run":
			req.ID = id + "/other"
		}
		if err := r.priorDecisionSources(ctx, req, current); err != nil {
			t.Fatal(err)
		}
		if mode == "current" {
			if len(current) != 3 {
				t.Fatal("missing exact direction", current)
			}
			for key, raw := range current {
				if key != "pr" && key != "assignment" && (value.Obj(raw)["body"] != "Retain the public API." || value.Obj(raw)["task"] != id+"/reconcile") {
					t.Fatal(raw)
				}
			}
		} else if len(current) != 2 {
			t.Fatal(mode, current)
		}
	}

	manifest, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := tasks.Key(store.Subject, id+"/reconcile", semanticLeafSkill, nil)
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	path := filepath.Join(store.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.priorDecisionSources(ctx, Request{ID: tasks.ID()}, value.Map{"pr": public}); err == nil {
		t.Fatal("accepted damaged original")
	}
}
