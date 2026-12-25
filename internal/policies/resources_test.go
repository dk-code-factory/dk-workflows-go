package policies

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionPolicyResourceAuthorityFreshAndLegacyAdmission(t *testing.T) {
	t.Parallel()
	for _, legacy := range []string{"fresh", "clarified-prepin", "complete-payload"} {
		t.Run(legacy, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, w := fixture(t)
			r.Directory = t.TempDir()
			if err := os.Mkdir(filepath.Join(r.Directory, "auth"), 0755); err != nil {
				t.Fatal(err)
			}
			p := admit(t, r, w, requestPolicy())
			if legacy == "clarified-prepin" {
				c := Context{Task: "run/0", Paths: []string{"auth/file.go"}, ChangeKinds: []string{"behavior"}, Evidence: value.Hash([]byte("legacy-source"))}
				if _, err := Evaluate(ctx, w, p, r, c); err == nil {
					t.Fatal("missing legacy clarification")
				}
				s, err := Read(ctx, w)
				if err != nil {
					t.Fatal(err)
				}
				for _, q := range s.Questions {
					if err = AnswerQuestion(ctx, w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Includes parsing", Interpretation: "Includes parsing"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			var before *State
			if legacy == "complete-payload" {
				if _, err := r.PinResources(ctx, w, p); err != nil {
					t.Fatal(err)
				}
				if err := w.PolicyControl(ctx, func(m value.Map) error {
					delete(value.Obj(m["go_decision_policies"]), "resource_authority")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := Read(ctx, w)
			if err != nil {
				t.Fatal(err)
			}
			pinned, err := r.PinResources(ctx, w, p)
			if err != nil {
				t.Fatal("valid first/legacy admission rejected", err)
			}
			after, err := Read(ctx, w)
			if err != nil || after.ResourceAuthority == nil || len(after.ResourceAuthority.Pins) != 1 {
				t.Fatal(after, err)
			}
			if !value.Equal(before.Profile, after.Profile) || !value.Equal(before.Questions, after.Questions) || !value.Equal(before.Assessments, after.Assessments) {
				t.Fatal("anchoring changed original policy/questions/native history")
			}
			for id, observation := range after.Resources {
				if after.ResourceAuthority.Pins[id] != value.MustDigest(observation) {
					t.Fatal("anchor did not identify exact payload")
				}
			}
			if legacy == "complete-payload" && !value.Equal(before.Resources, after.Resources) {
				t.Fatal("legacy payload was replaced with current reconstruction")
			}
			// An unrelated selector remains independent of this established policy.
			relevant, err := pinned.Relevant(p.Bindings[0], Context{Task: "run/other", Paths: []string{"docs/file.go"}, ChangeKinds: []string{"behavior"}})
			if err != nil || relevant {
				t.Fatal("anchoring broadened unrelated applicability", relevant, err)
			}
			// Structural scoped policy metadata still has its original selector.
			if !value.Equal(p.Bindings[0].Policy.Scope.Paths, []decisions.Selector{{Kind: "directory", Path: "auth"}}) {
				t.Fatal("legacy selector changed")
			}
		})
	}
}

func TestPermitAndTransitionUseCurrentCallContext(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, q := reportActionFixture(t)
	ctx := t.Context()
	if err := AnswerQuestion(ctx, w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit these bytes", Interpretation: "Permit these bytes", Permit: true}); err != nil {
		t.Fatal(err)
	}
	previous, cancel := context.WithCancel(ctx)
	r, err := r.PinResources(previous, w, p)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RequiredActionPermit(ctx, w, p, r, c, a, q.Policy); err != nil {
		t.Fatal("permit retained expired pinning context", err)
	}
	transition, err := PrepareActionTransition(ctx, w, p, r, c, a)
	if err != nil {
		t.Fatal("transition retained expired pinning context", err)
	}
	if err = transition.Consume(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestUnpinnedQuestionRequiresCurrentSelectorMatch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"historical", "direct", "unavailable-at-admission"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			historical := name == "historical"
			ctx := t.Context()
			r, w := fixture(t)
			r.Directory = t.TempDir()
			for _, name := range []string{"target", "other", "unrelated"} {
				if err := os.WriteFile(filepath.Join(r.Directory, name), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(r.Directory, "selector")
			policy := requestPolicy()
			policy.Interpretation = "structured"
			policy.Scope = Scope{Paths: []decisions.Selector{{Kind: "file", Path: "selector"}}}
			p := admit(t, r, w, policy)
			if name == "unavailable-at-admission" {
				if err := os.Symlink("missing", link); err != nil {
					t.Fatal(err)
				}
				var err error
				r, err = r.PinResources(ctx, w, p)
				if err != nil || len(r.resourcePins) != 0 {
					t.Fatal("expected an unavailable selector", r.resourcePins, err)
				}
				if err = os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("target", link); err != nil {
				t.Fatal(err)
			}
			c := Context{Task: "run/0"}
			a := Action{Boundary: "apply", Evidence: value.Hash([]byte("action")), Changes: []Change{{Path: "target", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}}
			if !historical {
				// The new target also matches the action. Only the retained route
				// distinguishes this selector movement from the original question.
				second := a.Changes[0]
				second.Path = "other"
				a.Changes = append(a.Changes, second)
			}
			if err := CheckAction(ctx, w, p, r, c, a); err == nil {
				t.Fatal("missing action gate")
			}
			state, err := Read(ctx, w)
			if err != nil || len(state.Questions) != 1 {
				t.Fatal(err, state)
			}
			if state.ResourceAuthority == nil || state.Resources[policy.ID].Routes["selector"] != "target" {
				t.Fatal("question omitted route pin", state)
			}
			if historical {
				// Earlier controls could contain action questions without any pins.
				if err = w.PolicyControl(ctx, func(m value.Map) error {
					record := value.Obj(m["go_decision_policies"])
					delete(record, "resources")
					delete(record, "resource_authority")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			for _, q := range state.Questions {
				answer := Answer{Question: q.ID, Governing: q.Governing, Permit: true, Statement: "Permit these bytes", Interpretation: "Permit these bytes"}
				for _, target := range []string{"other", "unrelated", "target"} {
					if err = os.Remove(link); err != nil {
						t.Fatal(err)
					}
					if err = os.Symlink(target, link); err != nil {
						t.Fatal(err)
					}
					err = AnswerQuestion(ctx, w, r, answer)
					if target != "target" {
						if err == nil {
							t.Fatal("accepted answer for moved selector")
						}
						if !historical && CheckAction(ctx, w, p, r, c, a) == nil {
							t.Fatal("delivered resolver lost the route established with the question")
						}
						if _, e := os.Stat(answerPath(w, q)); !os.IsNotExist(e) {
							t.Fatal("stale original persisted", e)
						}
					} else if err != nil {
						t.Fatal("restored selector rejected", err)
					}
				}
			}
		})
	}
}

func TestGlobRoutesThroughFutureChildrenOfFile(t *testing.T) {
	t.Parallel()
	r := Resolver{Directory: t.TempDir()}
	parent := filepath.Join(r.Directory, "file")
	if err := os.WriteFile(parent, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", filepath.Join(r.Directory, "alias")); err != nil {
		t.Fatal(err)
	}
	b := Binding{Policy: Policy{Scope: Scope{Paths: []decisions.Selector{{Kind: "glob", Path: "alias/sub/*.go"}}}}}
	before, err := r.resourceObservation(t.Context(), b)
	if err != nil || before.Routes["alias/sub"] != "file/sub" {
		t.Fatal(before, err)
	}
	for path, want := range map[string]bool{"unrelated.go": false, "file/sub/future.go": true, "alias/sub/future.go": true} {
		if got, err := r.Relevant(b, Context{Paths: []string{path}}); err != nil || got != want {
			t.Fatal(path, got, err)
		}
	}
	if err = os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(parent, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	after, err := r.resourceObservation(t.Context(), b)
	if err != nil || !value.Equal(before, after) {
		t.Fatal("route changed after creating ordinary directories", before, after, err)
	}
}
