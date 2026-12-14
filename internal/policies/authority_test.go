package policies

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionPolicyEffectiveDecisionAuthorityGovernsSourcesAndExceptions(t *testing.T) {
	t.Parallel()
	for _, exception := range []bool{false, true} {
		t.Run(map[bool]string{false: "decision-source", true: "exception-reference"}[exception], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, w := fixture(t)
			r.Upstream = "remote:github.com/upstream/repository"
			s, err := decisions.New(r.Locations, r.Repository, "")
			if err != nil {
				t.Fatal(err)
			}
			source, err := s.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:42", CheckedAt: "2026-12-14T12:00:00Z"}, []byte("Keep callback order"))
			if err != nil {
				t.Fatal(err)
			}
			d := decisions.Decision{ID: "callback-order", Revision: 1, Constraint: "Keep callback order", Rationale: "Preserve context", UnsafeSimplification: "Parallel callbacks", Consequence: "Requests share context", Scope: decisions.Scope{Statement: "All callbacks", Clauses: []decisions.Clause{{RepositoryWide: true}}}, Status: "confirmed", Sources: []string{source.ID}, DiscoveredAt: "2026-12-14T12:00:00Z", VerifiedAt: "2026-12-14T12:00:00Z", Verification: "verification"}
			if _, err = s.Update(ctx, "", func(c *decisions.Catalog) error {
				c.Assessments[d.Verification] = decisions.Assessment{Decision: d.ID, Supported: true, Explanation: "independent fixture", Execution: "native-fixture", At: d.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: d.Constraint, Subject: decisions.AssessmentSubject(d)}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err = s.PutDecision(ctx, "", d); err != nil {
				t.Fatal(err)
			}
			if _, _, err = s.PolicyEvidence(d.ID); err != nil {
				t.Fatal("fixture proof must be intact before configured authority checks", err)
			}
			loader := config.Loader{Locations: r.Locations}
			save := func(scope string, kinds, authors []string) string {
				t.Helper()
				path, err := loader.ScopePath(scope)
				if err != nil {
					t.Fatal(err)
				}
				if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{config.RepoDecisions: value.Map{"options": value.Map{"authority": value.Map{"kinds": kinds, "authors": authors}}}}}); err != nil {
					t.Fatal(err)
				}
				return path
			}
			save("", []string{"user"}, []string{"user:99"})
			save(r.Upstream, []string{"user"}, []string{"user:42"})
			policy := Policy{ID: "decision-gate", Source: Source{Kind: "decision", ID: d.ID, Quote: d.Constraint}, Instruction: "Ask before changing callback order", Scope: Scope{Paths: []decisions.Selector{{Kind: "directory", Path: "auth"}}}, Interpretation: "structured"}
			original := "Ask before exceptions to callback order"
			if exception {
				policy.Source = Source{Kind: "request", Quote: original}
				policy.Scope.DecisionExceptions = []string{d.ID}
			}
			withoutUpstream := r
			withoutUpstream.Upstream = ""
			if _, err = withoutUpstream.Admit(original, Admission{Policies: []Policy{policy}}); err == nil {
				t.Fatal("default/global authority ignored explicit upstream allowlist")
			}
			p, err := r.Admit(original, Admission{Policies: []Policy{policy}})
			if err != nil {
				t.Fatal("effective upstream authority not loaded", err)
			}
			if err = Bind(ctx, w, p); err != nil {
				t.Fatal(err)
			}
			if err = r.Current(p.Request, p.Bindings[0]); err != nil {
				t.Fatal(err)
			}
			scope := Context{Task: "run/0", Paths: []string{"auth/token.go"}, DecisionExceptions: []string{d.ID}}
			if _, err = Evaluate(ctx, w, p, r, scope); err != nil {
				t.Fatal(err)
			}
			if err = CheckWriteSources(p, r, scope); err == nil || !strings.Contains(err.Error(), "binding human gate") {
				t.Fatal("valid authority must reach the binding write gate", err)
			}
			// Repository precedence excludes an intact author and then its kind.
			repoPath := save(s.Repository, []string{"user"}, []string{"user:99"})
			for _, kinds := range [][]string{{"user"}, {"maintainer"}} {
				if kinds[0] == "maintainer" {
					save(s.Repository, kinds, []string{"user:42"})
				}
				if _, err = r.Admit(original, Admission{Policies: []Policy{policy}}); err == nil {
					t.Fatal("configured excluded author/kind admitted", kinds)
				}
				if err = r.Current(p.Request, p.Bindings[0]); err == nil {
					t.Fatal("authority change did not invalidate retained source", kinds)
				}
				if _, err = Evaluate(ctx, w, p, r, scope); err == nil {
					t.Fatal("changed authority reused governing policy", kinds)
				}
				if err = CheckWriteSources(p, r, scope); err == nil || strings.Contains(err.Error(), "binding human gate") {
					t.Fatal("write boundary did not detect changed source authority", kinds, err)
				}
				if _, err = Evaluate(ctx, w, p, r, Context{Task: "unrelated", Paths: []string{"docs/readme"}}); err != nil {
					t.Fatal("authority reassessment blocked unrelated scope", err)
				}
				if err = CheckWriteSources(p, r, Context{Task: "unrelated", Paths: []string{"docs/readme"}}); err != nil {
					t.Fatal("authority reassessment blocked unrelated write scope", err)
				}
			}
			if err = os.Remove(repoPath); err != nil {
				t.Fatal(err)
			}
			if err = r.Current(p.Request, p.Bindings[0]); err != nil {
				t.Fatal("restored exact authority did not preserve original binding", err)
			}
			// A changed effective policy remains governing even if this author is
			// still included; unrelated repository settings do not participate.
			save("remote:github.com/other/repository", []string{"maintainer"}, []string{"user:99"})
			if err = r.Current(p.Request, p.Bindings[0]); err != nil {
				t.Fatal("unrelated authority scope invalidated original", err)
			}
			save(r.Upstream, []string{"user"}, []string{"user:42", "user:99"})
			if err = r.Current(p.Request, p.Bindings[0]); err == nil {
				t.Fatal("changed effective authority projection was not reassessed")
			}
			state, err := Read(ctx, &tasks.Workflow{Root: w.Root})
			if err != nil || !value.Equal(state.Profile, p) {
				t.Fatal("authority reassessment rewrote admitted profile", state, err)
			}
		})
	}
}
