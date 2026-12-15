package policies

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Install actual base output verbatim. Relocation changes no authority or ID.
func baseActionFixture(t *testing.T, kind, phase string) (Resolver, *tasks.Workflow, *Profile, Context, Action, string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/base-actions-v0.json")
	if err != nil {
		t.Fatal(err)
	}
	var export struct {
		Base  string `json:"base"`
		Cases map[string]struct {
			Pending, Accepted value.Map
			Context           Context
			Action            Action
			Question          string
		} `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&export); err != nil || export.Base != "c64865eeaf759b948916b53963b3b4bd0156e5cc" {
		t.Fatal(err)
	}
	c := export.Cases[kind]
	record := c.Accepted
	if phase == "pending" {
		record = c.Pending
	}
	s, err := Load(record)
	if err != nil || s.Version != 0 {
		t.Fatal(s, err)
	}
	r, w := fixture(t)
	r.Repository = s.Profile.Repository
	r.Directory = t.TempDir()
	if kind != "add" {
		if err = os.WriteFile(filepath.Join(r.Directory, "protected"), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = storage.Write(filepath.Join(w.Root, "control.json"), record); err != nil {
		t.Fatal(err)
	}
	for id, q := range s.Questions {
		if q.Scope.ObservedSources != nil || q.ID != id {
			t.Fatal("fixture lost actual base shape", q)
		}
	}
	return r, w, s.Profile, c.Context, c.Action, c.Question
}

func TestBaseVersion0ActionIdentityAndFirstAnswer(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"accepted", "pending"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			r, w, p, c, a, id := baseActionFixture(t, "modify", phase)
			ctx := context.Background()
			before, readErr := storage.Read(filepath.Join(w.Root, "control.json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			old, loadErr := Load(before)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			q := old.Questions[id]
			if phase == "pending" {
				if err := AnswerQuestion(ctx, w, r, Answer{Question: id, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err != nil {
					t.Fatal("base pending first answer denied", err)
				}
			}
			accepted, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			for i := 0; i < 2; i++ {
				if err := CheckAction(ctx, &tasks.Workflow{Root: w.Root}, p, r, c, a); err != nil {
					t.Fatal("base action permit was not reused", err)
				}
			}
			after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			s, err := Read(ctx, w)
			if err != nil || len(s.Questions) != 1 || s.Version != 0 || s.QuestionHistory != nil || s.Questions[id].Scope.ObservedSources != nil || s.Questions[id].Answer.Source != value.Hash([]byte("Permit")) {
				t.Fatal("base history migrated, duplicated or lost", s, err)
			}
			if !value.Equal(accepted, after) || !value.Equal(old.Questions[id].Scope, s.Questions[id].Scope) || before["identity"] != after["identity"] || !value.Equal(before["tasks"], after["tasks"]) {
				t.Fatal("consumption changed original scope, identity or budgets")
			}
		})
	}
}

func TestBaseVersion0ActionFreshnessAndPlanDistinctions(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"source", "mode", "missing", "effect", "evidence", "governing", "profile", "route"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			r, w, p, c, a, id := baseActionFixture(t, "modify", "accepted")
			ctx := context.Background()
			before, readErr := storage.Read(filepath.Join(w.Root, "control.json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			old, loadErr := Load(before)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			switch damage {
			case "source":
				if err := os.WriteFile(filepath.Join(r.Directory, "protected"), []byte("drift"), 0600); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(filepath.Join(r.Directory, "protected"), 0644); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(filepath.Join(r.Directory, "protected")); err != nil {
					t.Fatal(err)
				}
			case "effect":
				a.Changes[0].After = value.Hash([]byte("broader effect"))
			case "evidence":
				c.Evidence = value.Hash([]byte("new selected evidence"))
			case "governing":
				p.Bindings[0].Governing = value.Hash([]byte("other authority"))
			case "profile":
				r.Repository = "foreign"
			case "route":
				if err := os.Rename(filepath.Join(r.Directory, "protected"), filepath.Join(r.Directory, "other")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("other", filepath.Join(r.Directory, "protected")); err != nil {
					t.Fatal(err)
				}
			}
			if err := CheckAction(ctx, w, p, r, c, a); err == nil {
				t.Fatal("old answer released changed authority", damage)
			}
			after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			s, err := Read(ctx, w)
			if err != nil {
				t.Fatal(err)
			}
			if !value.Equal(old.Questions[id], s.Questions[id]) || !value.Equal(before["tasks"], after["tasks"]) || before["identity"] != after["identity"] {
				t.Fatal("denial repinned old authority or budgets")
			}
			if damage == "effect" || damage == "evidence" {
				if len(s.Questions) != 2 {
					t.Fatal("changed proposal did not renew exact scope", s)
				}
				for newID, q := range s.Questions {
					if newID != id && q.Scope.ObservedSources == nil {
						t.Fatal("new v0 proposal stripped observations")
					}
				}
			}
		})
	}
	for _, kind := range []string{"unknown", "empty"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r, w, p, c, a, _ := baseActionFixture(t, kind, "accepted")
			before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			err := CheckAction(context.Background(), w, p, r, c, a)
			if (err != nil) != (kind == "unknown") {
				t.Fatal("unknown/empty distinction changed", kind, err)
			}
			after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			if !value.Equal(before, after) {
				t.Fatal("unchanged plan rewrote base history")
			}
		})
	}
}

func TestBaseVersion0PendingAnswerChecksApplyPreimage(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"bytes", "mode", "missing"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, w, _, _, _, id := baseActionFixture(t, "modify", "pending")
			s, _ := Read(context.Background(), w)
			q := s.Questions[id]
			path := filepath.Join(r.Directory, "protected")
			var err error
			switch mode {
			case "bytes":
				err = os.WriteFile(path, []byte("drift"), 0600)
			case "mode":
				err = os.Chmod(path, 0644)
			case "missing":
				err = os.Remove(path)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			if err = AnswerQuestion(context.Background(), w, r, Answer{Question: id, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err == nil {
				t.Fatal("first answer ignored current apply preimage")
			}
			after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			if string(before) != string(after) {
				t.Fatal("failed answer changed history")
			}
		})
	}
}

func TestBaseVersion0AllApplyPreimagesAndRenameAbsence(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"add", "delete", "mode", "rename"} {
		for _, damage := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/damage=%t", kind, damage), func(t *testing.T) {
				t.Parallel()
				r, w, p, c, a, id := baseActionFixture(t, kind, "pending")
				s, err := Read(context.Background(), w)
				if err != nil {
					t.Fatal(err)
				}
				q := s.Questions[id]
				if damage {
					path := "protected"
					if kind == "rename" {
						path = "destination"
					}
					if err = os.WriteFile(filepath.Join(r.Directory, path), []byte("foreign"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				before, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
				err = AnswerQuestion(context.Background(), w, r, Answer{Question: id, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true})
				if (err == nil) == damage {
					t.Fatal("old apply answer ignored preimage/absence", err)
				}
				if damage {
					after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
					if string(before) != string(after) {
						t.Fatal("failed old answer changed authority")
					}
					return
				}
				if err = CheckAction(context.Background(), w, p, r, c, a); err != nil {
					t.Fatal("unchanged exact old effect not consumable", err)
				}
				s, err = Read(context.Background(), w)
				if err != nil || len(s.Questions) != 1 || s.Questions[id].Scope.ObservedSources != nil {
					t.Fatal("old effect history changed", s, err)
				}
			})
		}
	}
}
