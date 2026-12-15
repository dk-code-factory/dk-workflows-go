package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func baseRuntimeActionFixture(t *testing.T, kind, phase string) (*Runtime, Request, policies.Action) {
	t.Helper()
	raw, err := os.ReadFile("testdata/base-actions-v0.json")
	if err != nil {
		t.Fatal(err)
	}
	var export struct {
		Base  string `json:"base"`
		Cases map[string]struct {
			Pending, Accepted value.Map
			Request           Request
			Action            policies.Action
			NativeFiles       map[string]string `json:"native_files"`
			OutcomeFiles      map[string]string `json:"outcome_files"`
		} `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&export); err != nil || export.Base != "c64865eeaf759b948916b53963b3b4bd0156e5cc" {
		t.Fatal(err)
	}
	f := export.Cases[kind]
	record := f.Accepted
	if phase == "pending" {
		record = f.Pending
	}
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "protected.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	control, err := tasks.CreateWorkflow(context.Background(), loc, f.Request.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(filepath.Join(control.Root, "control.json"), record); err != nil {
		t.Fatal(err)
	}
	root, _ := loc.Path("tasks")
	for name, encoded := range f.NativeFiles {
		b, e := base64.StdEncoding.DecodeString(encoded)
		if e != nil {
			t.Fatal(e)
		}
		path := filepath.Join(root, "native-results", name)
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path, b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	for name, encoded := range f.OutcomeFiles {
		b, e := base64.StdEncoding.DecodeString(encoded)
		if e != nil {
			t.Fatal(e)
		}
		path := filepath.Join(control.Root, "outcomes", name)
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path, b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	e := &Engine{Config: config.Loader{Locations: loc}, Repository: f.Request.DecisionPolicies.Repository, Lifecycle: control, PolicyDirectory: dir}
	return &Runtime{Engine: e, Locations: loc, Repository: e.Repository, Directory: dir}, f.Request, f.Action
}

func TestBaseVersion0RuntimeActionReuseAndNativeProof(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"permit", "assessment"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, request, a := baseRuntimeActionFixture(t, kind, "accepted")
			path := filepath.Join(r.Engine.Lifecycle.Root, "control.json")
			before, _ := storage.Read(path)
			calls := 0
			assessmentWorker(r, func(Request, value.Map) error {
				calls++
				return errors.New("existing legacy proof must avoid new native call")
			}, false)
			for i := 0; i < 2; i++ {
				if kind == "assessment" {
					if _, err := r.AssessDecisionAction(ctx, request, a, map[string]string{"protected.go": "new"}, "user-gate", false); err != nil {
						t.Fatal("actual base assessment not selected", err)
					}
				}
				if err := r.CheckDecisionAction(ctx, request, a); err != nil {
					t.Fatal("actual controller lost base authority", err)
				}
			}
			after, _ := storage.Read(path)
			if calls != 0 || !value.Equal(before, after) {
				t.Fatal("reuse changed native/task/history budget or called new native assessor", calls)
			}
		})
	}
}

func TestBaseVersion0RuntimePendingFirstAnswerAndFreshness(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"permit", "assessment"} {
		for _, damage := range []string{"none", "source", "mode", "effect", "evidence", "governing", "native-missing", "native-corrupt"} {
			if kind == "permit" && (damage == "native-missing" || damage == "native-corrupt") {
				continue
			}
			t.Run(kind+"/"+damage, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				phase := "accepted"
				if kind == "permit" {
					phase = "pending"
				}
				r, request, a := baseRuntimeActionFixture(t, kind, phase)
				w := r.Engine.Lifecycle
				s, err := policies.Read(ctx, w)
				if err != nil {
					t.Fatal(err)
				}
				// Answer the exact base pending action via the actual policy route. It has
				// no observed_sources; the consumer below still derives current evidence.
				if kind == "permit" {
					for _, q := range s.Questions {
						if q.Scope.ObservedSources != nil {
							t.Fatal("head-shaped legacy fixture")
						}
						if err = policies.AnswerQuestion(ctx, w, r.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err != nil {
							t.Fatal(err)
						}
					}
				}
				before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				old, _ := policies.Load(before)
				switch damage {
				case "source":
					err = os.WriteFile(filepath.Join(r.Directory, "protected.go"), []byte("drift"), 0600)
				case "mode":
					err = os.Chmod(filepath.Join(r.Directory, "protected.go"), 0644)
				case "effect":
					a.Changes[0].After = value.Hash([]byte("broader"))
				case "evidence":
					request.Inputs["worker_safe"] = false
				case "governing":
					request.DecisionPolicies.Bindings[0].Governing = value.Hash([]byte("other authority"))
				case "native-missing", "native-corrupt":
					root, _ := r.Locations.Path("tasks")
					for _, assessment := range old.Assessments {
						path := filepath.Join(root, "native-results", value.String(assessment.Reference["file"]))
						if damage == "native-missing" {
							err = os.Remove(path)
						} else {
							err = os.WriteFile(path, []byte("damaged native original"), 0600)
						}
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if damage == "native-missing" || damage == "native-corrupt" {
					calls := 0
					assessmentWorker(r, func(Request, value.Map) error {
						calls++
						return errors.New("missing legacy proof must not start another native task")
					}, false)
					if _, e := r.AssessDecisionAction(ctx, request, a, map[string]string{"protected.go": "new"}, "user-gate", false); e == nil || calls != 0 {
						t.Fatal("unavailable old proof acquired native authority", e, calls)
					}
				}
				err = r.CheckDecisionAction(ctx, request, a)
				if (err == nil) != (damage == "none") {
					t.Fatal("actual legacy controller freshness mismatch", damage, err)
				}
				after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				current, e := policies.Load(after)
				if e != nil {
					t.Fatal(e)
				}
				for id, q := range old.Questions {
					if !value.Equal(q, current.Questions[id]) {
						t.Fatal("old question or answer repinned")
					}
				}
				if !value.Equal(old.Assessments, current.Assessments) || !value.Equal(before["tasks"], after["tasks"]) || before["identity"] != after["identity"] {
					t.Fatal("denial rewrote original native proof or budgets")
				}
			})
		}
	}
}
