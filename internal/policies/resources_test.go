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
