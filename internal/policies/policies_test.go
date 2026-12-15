package policies

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func fixture(t *testing.T) (Resolver, *tasks.Workflow) {
	t.Helper()
	r := Resolver{Locations: storage.Locations{Home: t.TempDir()}, Repository: "remote:github.com/owner/repo"}
	w, err := tasks.CreateWorkflow(context.Background(), r.Locations, tasks.ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	return r, w
}
func requestPolicy() Policy {
	return Policy{ID: "security", Instruction: "Ask before changing authentication behavior", Source: Source{Kind: "request", Quote: "Ask before changing authentication behavior"}, Scope: Scope{Paths: []decisions.Selector{{Kind: "directory", Path: "auth"}}, ChangeKinds: []string{"behavior"}, Semantic: "authentication behavior"}, Interpretation: "semantic", Evidence: "The user requires a human gate for authentication changes", Ambiguity: "Does authentication behavior include token parsing?"}
}
func admit(t *testing.T, r Resolver, w *tasks.Workflow, policies ...Policy) *Profile {
	t.Helper()
	p, err := r.Admit("Ask before changing authentication behavior", Admission{Policies: policies})
	if err != nil {
		t.Fatal(err)
	}
	if err = Bind(context.Background(), w, p); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestDecisionPolicyScopedClarificationAndFreshSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, w := fixture(t)
	p := admit(t, r, w, requestPolicy())
	scope := Context{Task: "run/0", Paths: []string{"auth/token.go"}, ChangeKinds: []string{"behavior"}, Evidence: value.Hash([]byte("source-v1"))}
	for i := 0; i < 3; i++ {
		if _, err := Evaluate(ctx, w, p, r, scope); err == nil {
			t.Fatal("silence authorized ambiguous policy")
		}
	}
	state, err := Read(ctx, w)
	if err != nil || len(state.Questions) != 1 {
		t.Fatal(state, err)
	}
	var q Question
	for _, q = range state.Questions {
	}
	for _, bad := range []Answer{{Question: q.ID, Governing: value.Hash([]byte("foreign")), Statement: "Includes parsing", Interpretation: "Includes parsing"}, {Question: "wrong", Governing: q.Governing, Statement: "Includes parsing", Interpretation: "Includes parsing"}, {Question: q.ID, Governing: q.Governing, Statement: "", Interpretation: "Includes parsing"}, {Question: q.ID, Governing: q.Governing, Statement: "No answer supplied", Interpretation: "Includes parsing"}} {
		if err := AnswerQuestion(ctx, w, r, bad); err == nil {
			t.Fatal("accepted mismatched/absent user evidence", bad)
		}
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes. Includes parsing", Interpretation: "Includes parsing"}
	if err = AnswerQuestion(ctx, w, r, answer); err != nil {
		t.Fatal(err)
	}
	reopened := &tasks.Workflow{Root: w.Root}
	if err = AnswerQuestion(ctx, reopened, r, answer); err != nil {
		t.Fatal("duplicate answer was not idempotent", err)
	}
	if _, err = Evaluate(ctx, reopened, p, r, scope); err != nil {
		t.Fatal("applicable sourced answer not reused", err)
	}
	same := scope
	same.Task = "run/other"
	if _, err = Evaluate(ctx, reopened, p, r, same); err != nil {
		t.Fatal("same sourced scoped clarification repeated for sibling", err)
	}
	if err = CheckWrite(p, scope); err == nil {
		t.Fatal("clarification granted write permission")
	}
	answer.Statement = "No. Different clarification"
	if err = AnswerQuestion(ctx, reopened, r, answer); err == nil {
		t.Fatal("rewrote immutable answer")
	}
	for _, changed := range []Context{{Task: "run/1", Paths: []string{"auth/different.go"}, ChangeKinds: scope.ChangeKinds, Evidence: scope.Evidence}, {Task: scope.Task, Paths: scope.Paths, ChangeKinds: scope.ChangeKinds, Evidence: value.Hash([]byte("source-v2"))}} {
		if _, err = Evaluate(ctx, reopened, p, r, changed); err == nil {
			t.Fatal("foreign scope/evidence reused answer")
		}
	}
	unrelated := Context{Task: "run/2", Paths: []string{"docs/readme.md"}}
	if _, err = Evaluate(ctx, reopened, p, r, unrelated); err != nil {
		t.Fatal("unrelated work paused", err)
	}
	if err = CheckWrite(p, unrelated); err != nil {
		t.Fatal("unrelated write paused", err)
	}
}
func TestDecisionPolicyPreferenceFreshnessAndUnrelatedRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, w := fixture(t)
	store, err := preferences.New(r.Locations, "", r.Repository)
	if err != nil {
		t.Fatal(err)
	}
	rec := func(id, prompt, path string) value.Map {
		return value.Map{"id": id, "owner": value.Map{"type": "user"}, "prompt": prompt, "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": path}}}}
	}
	original := rec("auth-gate", "Ask before changing authentication behavior", "auth")
	proposal, err := store.Prepare(value.Map{"upsert": []any{original, rec("unrelated", "Keep documentation concise", "docs")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	policy := requestPolicy()
	// The preference record owns applicability; request-only kind restrictions
	// cannot narrow the broad sourced preference at admission.
	policy.Scope.ChangeKinds = nil
	policy.Source = Source{Kind: "preference", ID: "auth-gate", Quote: policy.Instruction}
	p := admit(t, r, w, policy)
	before, _ := os.ReadFile(store.Path)
	scope := Context{Task: "run/0", Paths: []string{"auth/token.go"}}
	if _, err = Evaluate(ctx, w, p, r, scope); err == nil {
		t.Fatal("missing clarification allowed")
	}
	state, _ := Read(ctx, w)
	var q Question
	for _, q = range state.Questions {
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Includes parsing", Interpretation: "Includes parsing"}
	if err = AnswerQuestion(ctx, w, r, answer); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(store.Path)
	if string(before) != string(after) {
		t.Fatal("policy admission changed preferences")
	}
	proposal, _ = store.Prepare(value.Map{"upsert": []any{rec("unrelated", "Use short documentation", "docs")}})
	if _, err = store.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, scope); err != nil {
		t.Fatal("unrelated catalog revision invalidated answer", err)
	}
	proposal, _ = store.Prepare(value.Map{"remove": []any{"auth-gate"}})
	if _, err = store.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, scope); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("deleted source removed original gate", err)
	}
	if err = AnswerQuestion(ctx, w, r, answer); err == nil {
		t.Fatal("stale source accepted answer")
	}
	if err = CheckWrite(p, scope); err == nil {
		t.Fatal("source deletion removed retained write restriction")
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "run/1", Paths: []string{"docs/a"}}); err != nil {
		t.Fatal("stale scoped source blocked unrelated work", err)
	}
	state, _ = Read(ctx, w)
	if len(state.Profile.Bindings) != 1 {
		t.Fatal("lost original gate")
	}
	corrupt := filepath.Join(w.Root, "control.json")
	m, _ := storage.Read(corrupt)
	delete(m, "go_decision_policies")
	if err = storage.Write(corrupt, m); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, scope); err == nil {
		t.Fatal("lost policy state recreated")
	}
}
func TestDecisionPolicyValidationAndWholeStop(t *testing.T) {
	t.Parallel()
	r, w := fixture(t)
	ctx := context.Background()
	bad := requestPolicy()
	bad.Source.Quote = "unseen quote"
	if _, err := r.Admit("original", Admission{Policies: []Policy{bad}}); err == nil {
		t.Fatal("invented source quote")
	}
	bad = requestPolicy()
	bad.Evidence = ""
	if _, err := r.Admit(bad.Source.Quote, Admission{Policies: []Policy{bad}}); err == nil {
		t.Fatal("unsourced semantic interpretation")
	}
	bad = requestPolicy()
	bad.StopWorkflow = true
	if err := bad.Validate(); err == nil {
		t.Fatal("scoped policy became whole stop")
	}
	stop := Policy{ID: "stop", Instruction: "Stop the whole workflow", Source: Source{Kind: "request", Quote: "Stop the whole workflow"}, Interpretation: "structured", StopWorkflow: true}
	p, err := r.Admit(stop.Instruction, Admission{Policies: []Policy{stop}})
	if err != nil {
		t.Fatal(err)
	}
	if err = Bind(ctx, w, p); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "unrelated", Paths: []string{}}); err == nil {
		t.Fatal("whole workflow stop skipped unrelated task")
	}
	if err = CheckWrite(p, Context{Task: "unrelated", Paths: []string{}}); err == nil {
		t.Fatal("whole stop permitted source write")
	}
	replacement := *p
	replacement.Bindings = []Binding{}
	if err = Bind(ctx, w, &replacement); err == nil {
		t.Fatal("configuration precedence replaced explicit user constraint")
	}
	var a Admission
	if err = Decode(value.Map{"policies": []any{}, "approved": true}, &a); err == nil {
		t.Fatal("accepted model authorization")
	}
}

func TestDecisionPolicyPreferenceScopeCannotBeNarrowedByInterpretation(t *testing.T) {
	t.Parallel()
	r, w := fixture(t)
	ctx := context.Background()
	store, err := r.preferences()
	if err != nil {
		t.Fatal(err)
	}
	record := value.Map{"id": "conditional", "owner": value.Map{"type": "user"}, "prompt": "Ask before security changes", "applies_to": []any{"implementation"}, "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "auth"}}, "exclude": []any{value.Map{"type": "directory", "path": "auth/generated"}}, "condition": "changes authentication behavior"}}
	proposal, err := store.Prepare(value.Map{"upsert": []any{record}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	policy := Policy{ID: "conditional", Source: Source{Kind: "preference", ID: "conditional", Quote: "Ask before security changes"}, Instruction: "Ask before security changes", Interpretation: "semantic", Evidence: "The preference is conditional; interpretation remains evidence"}
	p, err := r.Admit("original request", Admission{Policies: []Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	if err = Bind(ctx, w, p); err != nil {
		t.Fatal(err)
	}
	if p.Bindings[0].Policy.Ambiguity == "" || len(p.Bindings[0].Policy.Scope.Exclusions) != 1 {
		t.Fatal("lost original condition or exclusion")
	}
	for _, scope := range []Context{{Task: "0", Mode: "review", Paths: []string{"auth/a.go"}}, {Task: "1", Mode: "implementation", Paths: []string{"auth/generated/a.go"}}, {Task: "2", Mode: "implementation", Paths: []string{"docs/a"}}} {
		if _, err = Evaluate(ctx, w, p, r, scope); err != nil {
			t.Fatal("source applicability broadened", scope, err)
		}
	}
	policy.Scope.Paths = []decisions.Selector{{Kind: "file", Path: "auth/only-one.go"}}
	if _, err = r.Admit("original request", Admission{Policies: []Policy{policy}}); err == nil {
		t.Fatal("semantic interpretation weakened original preference scope")
	}
	scope := Context{Task: "0", Mode: "implementation", Paths: []string{"auth/a.go"}}
	if _, err = Evaluate(ctx, w, p, r, scope); err == nil {
		t.Fatal("conditional source silently applied")
	}
	// A source can become relevant to a formerly unrelated path; it then requires
	// fresh admission, while its original restriction is still retained.
	scopeRecord := value.Obj(record["scope"])
	scopeRecord["include"] = []any{value.Map{"type": "directory", "path": "payments"}}
	proposal, _ = store.Prepare(value.Map{"upsert": []any{record}})
	if _, err = store.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "other", Mode: "implementation", Paths: []string{"payments/a.go"}}); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("changed applicability silently broadened permission", err)
	}
	// Abstract (directory-free) action checks still consume the current source
	// scope union, even though they cannot supply filesystem resource identities.
	action := Action{Boundary: "apply", Evidence: value.Hash([]byte("current action evidence")), Changes: []Change{{Path: "payments/a.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}}
	if err = CheckAction(ctx, w, p, r, Context{Task: "other", Mode: "implementation"}, action); err == nil || !strings.Contains(err.Error(), "decision-policy governing source changed") {
		t.Fatal("abstract action dropped current preference scope", err)
	}
}
func TestDecisionPolicyDecisionExceptionsPreserveProofAuthority(t *testing.T) {
	t.Parallel()
	r, w := fixture(t)
	ctx := context.Background()
	store, err := decisions.New(r.Locations, r.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:42", CheckedAt: "2026-12-14T12:00:00Z"}, []byte("Keep security callbacks ordered"))
	if err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "callback-order", Revision: 1, Constraint: "Keep security callbacks ordered", Rationale: "Races otherwise lose security context", UnsafeSimplification: "Parallelize obvious callbacks", Consequence: "Different requests can share context", Scope: decisions.Scope{Statement: "All security callbacks", Clauses: []decisions.Clause{{RepositoryWide: true}}}, Status: "confirmed", Sources: []string{source.ID}, DiscoveredAt: "2026-12-14T12:00:00Z", VerifiedAt: "2026-12-14T12:00:00Z", Verification: "verification"}
	if _, err = store.Update(ctx, "", func(c *decisions.Catalog) error {
		c.Assessments[d.Verification] = decisions.Assessment{Decision: d.ID, Supported: true, Explanation: "offline independent fixture", Execution: "native-fixture", At: d.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: d.Constraint, Subject: decisions.AssessmentSubject(d)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	policy := Policy{ID: "exception", Source: Source{Kind: "decision", ID: d.ID, Quote: d.Constraint}, Instruction: "Ask before exceptions to callback ordering", Scope: Scope{DecisionExceptions: []string{d.ID}}, Interpretation: "structured"}
	p, err := r.Admit("original", Admission{Policies: []Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	if err = Bind(ctx, w, p); err != nil {
		t.Fatal(err)
	}
	if p.Bindings[0].Authority != "user" {
		t.Fatal("lost original decision authority")
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "0"}); err != nil {
		t.Fatal(err)
	}
	// Proof loss/corruption is not a model's confidence-based waiver.
	if err = os.WriteFile(filepath.Join(store.Root, "proofs", source.SHA256), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "0"}); err == nil {
		t.Fatal("corrupt decision proof admitted")
	}
	if _, err = Evaluate(ctx, w, p, r, Context{Task: "other", DecisionExceptions: []string{"unrelated"}}); err != nil {
		t.Fatal("unrelated exception work blocked", err)
	}
}

func TestDecisionPolicyCorruptAnswerEvidenceFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, w := fixture(t)
	p := admit(t, r, w, requestPolicy())
	scope := Context{Task: "run/0", Paths: []string{"auth/a.go"}}
	if _, err := Evaluate(ctx, w, p, r, scope); err == nil {
		t.Fatal("ambiguous scope admitted")
	}
	state, _ := Read(ctx, w)
	var q Question
	for _, q = range state.Questions {
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Includes parsing", Interpretation: "Includes parsing"}
	if err := AnswerQuestion(ctx, w, r, answer); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "control.json")
	raw, _ := storage.Read(path)
	questions := value.Obj(value.Obj(raw["go_decision_policies"])["questions"])
	value.Obj(value.Obj(questions[q.ID])["answer"])["statement"] = "Includes parsing but altered original evidence"
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := Evaluate(ctx, w, p, r, scope); err == nil {
		t.Fatal("corrupt explicit answer source silently reused")
	}
}

func TestDecisionPolicyRelativeTaskScopesSurviveControllerRouting(t *testing.T) {
	t.Parallel()
	p := requestPolicy()
	p.Scope.Tasks = []string{"0"}
	p.Scope.Paths = nil
	p.Scope.ChangeKinds = nil
	for _, task := range []string{"run/0", "run/dk-pr-fix/0", "run/dk-pr-fix/0/child"} {
		if !Matches(p, Context{Task: task, Root: "run", Origins: []string{"run/0/child"}}) {
			t.Fatal("routing dropped scoped gate", task)
		}
	}
	for _, task := range []string{"run/1/0", "run/1/0/child"} {
		if Matches(p, Context{Task: task, Root: "run"}) {
			t.Fatal("direct selector matched an unrelated nested slot", task)
		}
	}
	if Matches(p, Context{Task: "run/dk-pr-fix/1", Root: "run", Origins: []string{"run/1"}}) {
		t.Fatal("unrelated routed sibling gated")
	}
}
