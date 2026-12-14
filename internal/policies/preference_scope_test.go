package policies

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionPolicyPreferenceCannotAddKindOrExceptionRestrictions(t *testing.T) {
	t.Parallel()
	for _, dimension := range []string{"change-kinds", "decision-exceptions"} {
		t.Run(dimension, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, _ := fixture(t)
			store, err := r.preferences()
			if err != nil {
				t.Fatal(err)
			}
			record := value.Map{"id": "security", "owner": value.Map{"type": "user"}, "prompt": "Ask before security changes", "applies_to": []any{"implementation"}, "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "auth"}}, "exclude": []any{value.Map{"type": "directory", "path": "auth/generated"}}, "condition": "changes authentication behavior"}}
			other := value.Map{"id": "other", "owner": value.Map{"type": "user"}, "prompt": "Ask before documentation changes", "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "docs"}}}}
			save := func() {
				t.Helper()
				proposal, err := store.Prepare(value.Map{"upsert": []any{record, other}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Commit(ctx, proposal); err != nil {
					t.Fatal(err)
				}
			}
			save()
			policy := Policy{ID: "preference", Source: Source{Kind: "preference", ID: "security", Quote: "Ask before security changes"}, Instruction: "Ask before security changes", Interpretation: "semantic", Evidence: "Original preference owns the broad scope"}
			if dimension == "change-kinds" {
				policy.Scope.ChangeKinds = []string{"behavior"}
			} else {
				decisionsStore, err := decisions.New(r.Locations, r.Repository, "")
				if err != nil {
					t.Fatal(err)
				}
				source, err := decisionsStore.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:42", CheckedAt: "2026-12-14T12:00:00Z"}, []byte("Keep security callbacks ordered"))
				if err != nil {
					t.Fatal(err)
				}
				d := decisions.Decision{ID: "callback-order", Revision: 1, Constraint: "Keep security callbacks ordered", Rationale: "Races lose context", UnsafeSimplification: "Parallel callbacks", Consequence: "Requests share context", Scope: decisions.Scope{Statement: "All callbacks", Clauses: []decisions.Clause{{RepositoryWide: true}}}, Status: "confirmed", Sources: []string{source.ID}, DiscoveredAt: "2026-12-14T12:00:00Z", VerifiedAt: "2026-12-14T12:00:00Z", Verification: "verification"}
				if _, err = decisionsStore.Update(ctx, "", func(c *decisions.Catalog) error {
					c.Assessments[d.Verification] = decisions.Assessment{Decision: d.ID, Supported: true, Explanation: "offline independent fixture", Execution: "native-fixture", At: d.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: d.Constraint, Subject: decisions.AssessmentSubject(d)}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err = decisionsStore.PutDecision(ctx, "", d); err != nil {
					t.Fatal(err)
				}
				if _, _, err = decisionsStore.PolicyEvidence(d.ID); err != nil {
					t.Fatal("exception rejection must not depend on an invalid proof", err)
				}
				policy.Scope.DecisionExceptions = []string{d.ID}
			}
			if _, err = r.Admit("original", Admission{Policies: []Policy{policy}}); err == nil || !strings.Contains(err.Error(), "cannot narrow") {
				t.Fatal("caller narrowed a broad sourced preference", dimension, err)
			}
			unsupported := policy.Scope
			policy.Scope = Scope{}
			p, err := r.Admit("original", Admission{Policies: []Policy{policy}})
			if err != nil {
				t.Fatal(err)
			}
			if p.Bindings[0].Authority != "preference:user" || p.Bindings[0].Policy.Ambiguity == "" || !strings.Contains(p.Bindings[0].Policy.Scope.Semantic, "changes authentication behavior") {
				t.Fatal("source provenance/condition was lost", p)
			}
			// Preserve old retained profile bytes and exception proofs, while making
			// their unsupported extra dimensions unable to waive source scope.
			legacy, err := Freeze(p)
			if err != nil {
				t.Fatal(err)
			}
			legacy.Bindings[0].Policy.Scope.ChangeKinds = unsupported.ChangeKinds
			legacy.Bindings[0].Policy.Scope.DecisionExceptions = unsupported.DecisionExceptions
			legacy.Bindings[0].Governing, err = r.exceptions(legacy.Bindings[0].Policy, legacy.Bindings[0].Governing)
			if err != nil {
				t.Fatal(err)
			}
			for _, selected := range []*Profile{p, legacy} {
				w, err := tasks.CreateWorkflow(ctx, r.Locations, tasks.ID(), "")
				if err != nil {
					t.Fatal(err)
				}
				if err = Bind(ctx, w, selected); err != nil {
					t.Fatal(err)
				}
				affected := Context{Task: "run/0", Mode: "implementation", Paths: []string{"auth/token.go"}, Evidence: value.Hash([]byte("same-scope")), ChangeKinds: []string{"documentation"}, DecisionExceptions: []string{"unrelated"}}
				for _, known := range []bool{true, false} {
					c := affected
					if !known {
						c.ChangeKinds, c.DecisionExceptions = nil, nil
					}
					if _, err = Evaluate(ctx, w, selected, r, c); err == nil || !strings.Contains(err.Error(), "scoped policy clarification") {
						t.Fatal("known mismatch or unknown facts waived original scope", known, err)
					}
					if err = CheckWrite(selected, c); err == nil {
						t.Fatal("immutable write boundary lost source scope", known)
					}
					if err = CheckWriteSources(selected, r, c); err == nil || !strings.Contains(err.Error(), "binding human gate") {
						t.Fatal("current-source write boundary lost scope", known, err)
					}
				}
				before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				// Unrelated preference edits must not invalidate this source or answers.
				other["prompt"] = "Ask before documentation changes; unrelated update"
				save()
				if err = r.Current(selected.Request, selected.Bindings[0]); err != nil {
					t.Fatal("unrelated source update invalidated governing evidence", err)
				}
				for _, c := range []Context{{Task: "other", Mode: "review", Paths: affected.Paths}, {Task: "other", Mode: "implementation", Paths: []string{"auth/generated/a.go"}}, {Task: "other", Mode: "implementation", Paths: []string{"docs/a.go"}}} {
					if _, err = Evaluate(ctx, w, selected, r, c); err != nil {
						t.Fatal("unrelated retained scope was blocked", c, err)
					}
					if err = CheckWriteSources(selected, r, c); err != nil {
						t.Fatal("unrelated write scope was blocked", c, err)
					}
				}
				after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				if !value.Equal(before, after) {
					t.Fatal("read-only unrelated evaluations changed retained originals")
				}
			}
			// Both admitted and newly broadened current source scope govern known
			// mismatches; a source edit pauses them, and leaves unrelated work alone.
			value.Obj(record["scope"])["include"] = []any{value.Map{"type": "directory", "path": "payments"}}
			save()
			for _, path := range []string{"auth/a.go", "payments/a.go"} {
				c := Context{Task: "run/other", Mode: "implementation", Paths: []string{path}, ChangeKinds: []string{"documentation"}, DecisionExceptions: []string{"unrelated"}}
				if _, err = Evaluate(ctx, nil, legacy, r, c); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
					t.Fatal("current/admitted source applicability disappeared", path, err)
				}
				if err = CheckWriteSources(legacy, r, c); err == nil {
					t.Fatal("stale current/admitted source allowed a write", path)
				}
			}
			if err = CheckWriteSources(legacy, r, Context{Task: "other", Paths: []string{"docs/a.go"}}); err != nil {
				t.Fatal("source reassessment blocked unrelated work", err)
			}
		})
	}
}
