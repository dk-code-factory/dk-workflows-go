package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPreferenceConflictReview(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"accepted", "conflict", "omitted", "unresolved", "changed", "stale", "tampered"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, req := configRequestFixture(t)
			r.Directory = t.TempDir()
			req.Invocation.Skill = "dk-workflows:dk-preferences"
			req.Invocation.Instructions = "Use table tests except for the legacy package."
			store, err := preferences.New(r.Locations, r.Directory, "remote:"+r.Repository)
			if err != nil {
				t.Fatal(err)
			}
			prior := value.Map{"id": "old", "owner": value.Map{"type": "user"}, "prompt": "Use one test per input", "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "legacy"}}}}
			p, err := store.Prepare(value.Map{"upsert": []any{prior}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Commit(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			change := func(text string) {
				if err := os.WriteFile(filepath.Join(r.Directory, "AGENTS.md"), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			change("Keep legacy tests separate")
			reviewed := false
			r.Engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				if !child.configurationOnly {
					return Outcome{}, os.ErrPermission
				}
				if child.Inputs["proposal"] == nil {
					next := value.Map{"id": "new", "owner": value.Map{"type": "repo", "repository": store.Repository}, "prompt": "Use table tests", "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "."}}, "exclude": []any{value.Map{"type": "directory", "path": "legacy"}}}}
					return complete(child, value.Map{"kind": "propose", "summary": "table tests", "changes": value.Map{"upsert": []any{next}}}), nil
				}
				reviewed = true
				refs := value.List(child.Inputs["candidates"])
				if len(refs) < 2 {
					t.Fatal(refs)
				}
				report := value.Map{"kind": "review", "reviewed": refs, "summary": "Legacy excluded", "unresolved": []any{}}
				switch mode {
				case "conflict":
					report["kind"] = "clarify"
				case "omitted":
					report["reviewed"] = refs[1:]
				case "changed":
					change("Changed")
				case "unresolved":
					report["unresolved"] = []any{"conflict"}
				}
				return complete(child, report), nil
			})
			out, err := r.Engine.Execute(t.Context(), req)
			if !reviewed || out.Complete {
				t.Fatal(out, err)
			}
			if mode == "changed" || mode == "unresolved" || mode == "omitted" {
				if err == nil {
					t.Fatal(out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "conflict" {
				if out.Report["proposal"] != nil || out.Report["kind"] != "clarify" {
					t.Fatal(out)
				}
				return
			}
			proposal := value.Obj(out.Report["proposal"])
			if mode == "stale" {
				change("Changed")
			}
			if mode == "tampered" {
				value.Obj(proposal["changes"])["remove"] = []any{"old"}
			}
			_, err = r.Engine.Config.CommitPreferences(t.Context(), req.ID, r.Directory, r.Repository, store, proposal)
			if (err == nil) != (mode == "accepted") {
				t.Fatal(err)
			}
			visible, err := store.List()
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if mode == "accepted" {
				want = 2
			}
			if len(value.List(visible["records"])) != want {
				t.Fatal(visible)
			}
			if want == 2 {
				record, err := store.Show("new")
				if err != nil {
					t.Fatal(err)
				}
				markdown, err := preferences.Render(record)
				if err != nil || !strings.Contains(markdown, "Use table tests") || !strings.Contains(markdown, "legacy") {
					t.Fatal(markdown, err)
				}
			}
		})
	}
}
