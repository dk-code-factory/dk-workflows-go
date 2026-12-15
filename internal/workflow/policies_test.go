package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func policyFixture(t *testing.T, loc storage.Locations, repository, path string, ambiguous bool) *policies.Profile {
	t.Helper()
	policy := policies.Policy{ID: "user-gate", Source: policies.Source{Kind: "request", Quote: "Ask me before editing sensitive behavior"}, Instruction: "Ask me before editing sensitive behavior", Scope: policies.Scope{Paths: []decisions.Selector{{Kind: "file", Path: path}}}, Interpretation: "semantic", Evidence: "The original user requested a binding gate, including obvious fixes"}
	if ambiguous {
		policy.Ambiguity = "Does the named sensitive behavior include this source?"
	}
	p, err := (policies.Resolver{Locations: loc, Repository: repository}).Admit(policy.Source.Quote, policies.Admission{Policies: []policies.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestDecisionPolicyEngineClarificationScopesAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	w, err := tasks.CreateWorkflow(ctx, loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"sensitive.go", "independent.go"} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	profile := policyFixture(t, loc, "remote:github.com/o/r", "sensitive.go", true)
	if err = policies.Bind(ctx, w, profile); err != nil {
		t.Fatal(err)
	}
	request := lifecyclePlan(id)
	calls := value.List(request.Invocation.Options["tasks"])
	calls[0] = value.Map{"skill": "test:equivalent", "role": "reviewer"}
	calls[1] = value.Map{"skill": "test:equivalent", "role": "reviewer"}
	request.DecisionPolicies = profile
	request.Inputs["task_bindings"] = value.Map{"0": value.Map{"paths": []any{"sensitive.go"}}, "1": value.Map{"paths": []any{"sensitive.go"}}, "2": value.Map{"paths": []any{"independent.go"}}}
	counts := map[string]int{}
	var mu sync.Mutex
	run := func() (Outcome, error) {
		control, _ := tasks.OpenWorkflow(loc, id, "")
		e := Engine{Config: config.Loader{Locations: loc}, Repository: profile.Repository, PolicyDirectory: dir, Lifecycle: control, ExecutionIdentity: "same-permissions", Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
			mu.Lock()
			counts[r.ID]++
			mu.Unlock()
			if !value.Equal(r.DecisionPolicies, profile) {
				t.Error("child lost binding policy")
			}
			return Outcome{Complete: true, Report: value.Map{"complete": true, "original": r.ID}}, nil
		}), Freshness: func(context.Context, Request) (tasks.Capture, error) {
			return tasks.Capture{Fingerprint: "same-source", Cacheable: true}, nil
		}}
		return e.Execute(ctx, request)
	}
	out, err := run()
	if err == nil || out.Complete || counts[id+"/0"] != 0 || counts[id+"/1"] != 0 || counts[id+"/2"] != 1 {
		t.Fatal(out, err, counts)
	}
	state, err := policies.Read(ctx, w)
	if err != nil || len(state.Questions) != 1 {
		t.Fatal(state, err)
	}
	controlBefore, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	sibling := value.Clone(value.Obj(controlBefore["tasks"])[id+"/2"])
	before, err := w.Outcome(value.Obj(sibling))
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = run(); err == nil {
		t.Fatal("silence allowed policy")
	}
	state, _ = policies.Read(ctx, w)
	if len(state.Questions) != 1 || counts[id+"/2"] != 1 {
		t.Fatal("duplicate question/paid sibling", state, counts)
	}
	var q policies.Question
	for _, q = range state.Questions {
	}
	if err = policies.AnswerQuestion(ctx, w, policies.Resolver{Locations: loc, Repository: profile.Repository}, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes this source", Interpretation: "includes this source"}); err != nil {
		t.Fatal(err)
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err = run()
	// The descendant now consumes a substantive predecessor report. Its
	// applicability needs its own answer; the earlier semantic original stays.
	if err == nil || out.Complete || counts[id+"/0"] != 1 || counts[id+"/1"] != 0 {
		t.Fatal(out, err, counts)
	}
	if answerPolicyQuestions(t, w, loc, profile.Repository) != 1 {
		t.Fatal("changed semantic dependency did not receive its scoped clarification")
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err = run()
	if err != nil || !out.Complete || counts[id+"/0"] != 1 || counts[id+"/1"] != 1 || counts[id+"/2"] != 1 {
		t.Fatal(out, err, counts)
	}
	controlAfter, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	if !value.Equal(sibling, value.Obj(controlAfter["tasks"])[id+"/2"]) {
		t.Fatal("completed sibling or allowances changed")
	}
	after, err := w.Outcome(value.Obj(value.Obj(controlAfter["tasks"])[id+"/2"]))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("original sibling changed")
	}

}
func TestDecisionPolicyWriteToolsWithholdBeforeEffectAndKeepReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	if err := os.Mkdir(filepath.Join(dir, "protected"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "protected", "file.go"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("protected", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	profile := policyFixture(t, loc, "repo", "protected/file.go", false)
	r := Request{ID: "fix", Role: "implementation", DecisionPolicies: profile}
	tools, err := ScopedRepositoryTools(dir, true, r)
	if err != nil {
		t.Fatal(err)
	}
	// Mutating the caller's pointer after delivery cannot remove the gate.
	profile.Bindings = nil
	write := validationTool(t, tools, "write_file")
	for _, path := range []string{"protected/file.go", "alias/file.go"} {
		raw, _ := json.Marshal(value.Map{"path": path, "content": "obviously correct fix", "expected_sha256": value.Hash([]byte("original"))})
		if _, err = write.Execute(ctx, raw); err == nil || !strings.Contains(err.Error(), "binding human gate") {
			t.Fatal("affected write escaped", path, err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "protected", "file.go"))
	if string(data) != "original" {
		t.Fatal("gate checked after effect")
	}
	read := validationTool(t, tools, "read_file")
	if _, err = read.Execute(ctx, json.RawMessage(`{"path":"protected/file.go"}`)); err != nil {
		t.Fatal("read blocked", err)
	}
	if _, err = write.Execute(ctx, json.RawMessage(`{"path":"unrelated.go","content":"allowed","expected_sha256":""}`)); err != nil {
		t.Fatal("unrelated write blocked", err)
	}
	unknown := policyFixture(t, loc, "repo", "unrelated.go", false)
	unknown.Version = 99
	if _, err = ScopedRepositoryTools(dir, true, Request{DecisionPolicies: unknown}); err == nil {
		t.Fatal("unknown policy admitted")
	}
}
func TestDecisionPolicyValidationSourceWritesAndUnknownSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, r, calls := validationFixture(t, "local")
	p := policyFixture(t, b.Config.Locations, b.Repository, "regression_test.go", false)
	p.Bindings[0].Policy.Scope.Semantic = "affects correctness"
	r.DecisionPolicies = p
	b.Operations = []ValidationOperation{{ID: "source-write", Revision: "fixture-v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Execute: func(context.Context) (value.Map, error) { *calls++; return value.Map{"effect": "applied"}, nil }}}
	tools, err := b.Tools(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	p.Bindings = []policies.Binding{}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), "source-write"); err == nil || *calls != 0 {
		t.Fatal("semantic gate permitted callback", err, *calls)
	}
	// An explicitly empty effect plan proves this callback changes no sources.
	b.Operations[0].Changes = []policies.Change{}
	// A gate for a distinct source does not withhold an unrelated recipe.
	r.DecisionPolicies = policyFixture(t, b.Config.Locations, b.Repository, "elsewhere.go", false)
	tools, err = b.Tools(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), "source-write"); err != nil || *calls != 1 {
		t.Fatal("unrelated callback blocked", err, *calls)
	}
	r.DecisionPolicies = policyFixture(t, b.Config.Locations, b.Repository, "regression_test.go", false)
	b.Operations[0].Effect = ValidationReadOnly
	tools, err = b.Tools(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), "source-write"); err != nil || *calls != 2 {
		t.Fatal("read-only validation blocked", err, *calls)
	}
}

func TestDecisionPolicyEnabledWriteRechecksChangedPreferenceAndPhysicalScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	repository := "remote:github.com/o/r"
	if err := os.Mkdir(filepath.Join(dir, "protected"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "protected/new.go"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("protected", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	store, err := preferences.New(loc, dir, repository)
	if err != nil {
		t.Fatal(err)
	}
	record := value.Map{"id": "gate", "owner": value.Map{"type": "user"}, "prompt": "Ask before security changes", "scope": value.Map{"include": []any{value.Map{"type": "file", "path": "original.go"}}}}
	save := func() {
		t.Helper()
		proposal, err := store.Prepare(value.Map{"upsert": []any{record}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.Commit(ctx, proposal); err != nil {
			t.Fatal(err)
		}
	}
	save()
	policy := policies.Policy{ID: "gate", Source: policies.Source{Kind: "preference", ID: "gate", Quote: "Ask before security changes"}, Instruction: "Ask before security changes", Interpretation: "structured"}
	profile, err := (policies.Resolver{Locations: loc, Repository: repository, Directory: dir}).Admit("original request", policies.Admission{Policies: []policies.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{Directory: dir, Locations: loc, Repository: repository}
	tools, err := runtime.RepositoryTools(true, Request{ID: "fix", Role: "implementation", DecisionPolicies: profile})
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(record["scope"])["include"] = []any{value.Map{"type": "file", "path": "protected/new.go"}}
	save()
	// Existing delivered tools must observe newly relevant changed source scope,
	// including through physical aliases; caller pointer mutation cannot bypass it.
	profile.Bindings = []policies.Binding{}
	write := validationTool(t, tools, "write_file")
	raw, _ := json.Marshal(value.Map{"path": "alias/new.go", "content": "obvious fix", "expected_sha256": value.Hash([]byte("original"))})
	if _, err = write.Execute(ctx, raw); err == nil {
		t.Fatal("changed governing source escaped before-effect check")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "protected/new.go"))
	if string(data) != "original" {
		t.Fatal("source check ran after effect")
	}
	if _, err = write.Execute(ctx, json.RawMessage(`{"path":"unrelated.go","content":"allowed","expected_sha256":""}`)); err != nil {
		t.Fatal("changed scoped policy blocked unrelated write", err)
	}
}

func TestDecisionPolicyDirectoryRecipeCannotHideNewGatedOutput(t *testing.T) {
	t.Parallel()
	b, r, calls := validationFixture(t, "local")
	if err := os.Mkdir(filepath.Join(b.Directory, "output"), 0700); err != nil {
		t.Fatal(err)
	}
	r.DecisionPolicies = policyFixture(t, b.Config.Locations, b.Repository, "output/new.go", false)
	b.Operations = []ValidationOperation{{ID: "generator", Revision: "fixture-v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"output"}, Execute: func(context.Context) (value.Map, error) { *calls++; return value.Map{"complete": true}, nil }}}
	tools, err := b.Tools(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), "generator"); err == nil || *calls != 0 {
		t.Fatal("unknown new effect scope authorized callback", err, *calls)
	}
}
