package workflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitControllerRequirementReassessmentRefreshesImplementation(t *testing.T) {
	t.Parallel()
	testCommitControllerRefresh(t, false)
}
func TestCommitControllerDesignReassessmentRefreshesImplementation(t *testing.T) {
	t.Parallel()
	testCommitControllerRefresh(t, true)
}
func testCommitControllerRefresh(t *testing.T, design bool) {
	t.Helper()
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{{Kind: "add", Path: "owned", Content: "original implementation\n", Mode: 0644}}
	status, e := f.run(nil)
	if e != nil || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status, e)
	}
	priorPlan, state, e := f.last.Workspace.ReconcileCommits(context.Background())
	if e != nil || state != "applied" {
		t.Fatal(state, e)
	}
	priorNative, e := tasks.ValidateNativeReceipt(context.Background(), f.loc, f.id+"/implementation", priorPlan.Implementation)
	if e != nil {
		t.Fatal(e)
	}
	originalCommit, e := tasks.Git(context.Background(), f.last.Directory, "cat-file", "commit", priorPlan.After.Head)
	if e != nil {
		t.Fatal(e)
	}
	old, e := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	original, e := f.last.Effects.Read()
	if e != nil {
		t.Fatal(e)
	}
	status, e = f.run(&tasks.Continuation{})
	if e != nil || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal("unchanged restart lost reusable implementation", status, e)
	}
	reused, e := f.last.Effects.Read()
	if e != nil || !value.Equal(original, reused) || f.calls[f.id+"/implementation"] != 1 {
		t.Fatal("unchanged restart replayed/reset native work", e, f.calls)
	}
	f.body += "\n- [ ] Handle revised input semantics"
	if design {
		f.designA = "Use a streaming state machine for revised input semantics"
	}
	f.implementationEffects = []fileEffect{{Kind: "modify", Path: "owned", Expected: value.Hash([]byte("original implementation\n")), ExpectedMode: 0644, Content: "updated implementation\n", Mode: 0644}}
	status, e = f.run(&tasks.Continuation{})
	if e != nil {
		t.Fatal(e)
	}
	if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] == "draft" || f.calls[f.id+"/implementation"] != 1 {
		t.Fatal("ordinary resume accepted/replayed stale requirements", status, f.calls)
	}
	status, e = f.run(&tasks.Continuation{Retry: true})
	if e != nil {
		t.Fatal(e)
	}
	if design {
		q := value.Obj(issueAlternativesReport(status)["question"])
		if q["id"] == nil || f.calls[f.id+"/implementation"] != 1 {
			t.Fatal("changed design bypassed fresh selection", status, f.calls)
		}
		f.answer(q, "a")
		status, e = f.run(&tasks.Continuation{})
		if e != nil {
			t.Fatal(e)
		}
		if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] == "draft" || f.calls[f.id+"/implementation"] != 1 {
			t.Fatal("new choice silently refreshed without affected-stage reassessment", status, f.calls)
		}
		status, e = f.run(&tasks.Continuation{Retry: true})
		if e != nil {
			t.Fatal(e)
		}
	}
	if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" || f.calls[f.id+"/implementation"] != 2 {
		t.Fatal("new alternatives proof reused stale implementation", status, f.calls)
	}
	if f.calls[f.id+"/commit-preparation"] != 2 {
		t.Fatal("refreshed native generation did not receive one fresh preparation", f.calls)
	}
	assertCommitRefreshHistory(t, f, original)
	retainedNative, e := tasks.ValidateNativeReceipt(context.Background(), f.loc, f.id+"/implementation", priorPlan.Implementation)
	if e != nil || !value.Equal(priorNative, retainedNative) {
		t.Fatal("original native implementation changed", e)
	}
	retainedCommit, e := tasks.Git(context.Background(), f.last.Directory, "cat-file", "commit", priorPlan.After.Head)
	if e != nil || !bytes.Equal(originalCommit, retainedCommit) {
		t.Fatal("original commit changed", e)
	}
	current, e := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit")
	if e != nil || current == old {
		t.Fatal("refreshed implementation not committed", current, e)
	}
	raw, e := tasks.Git(context.Background(), f.last.Directory, "show", "HEAD:owned")
	if e != nil || string(raw) != "updated implementation\n" {
		t.Fatal("old implementation published after reassessment", string(raw), e)
	}
	if _, e = tasks.Git(context.Background(), f.last.Directory, "merge-base", "--is-ancestor", old, "HEAD"); e != nil {
		t.Fatal("old accepted history replaced", e)
	}
}

func TestCommitControllerPendingIntentReassessmentRefreshesImplementation(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{{Kind: "add", Path: "owned", Content: "original implementation\n", Mode: 0644}}
	var prior gitstate.CommitPlan
	f.beforeDevelop = func(r *Runtime) {
		r.commitPlanningFault = func(phase string, p gitstate.CommitPlan) error {
			if prior.ID == "" && phase == "after-plan-pointer" {
				prior = p
				return errors.New("lost ordinary planning response")
			}
			return nil
		}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	if prior.ID == "" || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "commit-preparation" {
		t.Fatal(status, prior)
	}
	oldNative, e := tasks.ValidateNativeReceipt(context.Background(), f.loc, f.id+"/implementation", prior.Implementation)
	if e != nil {
		t.Fatal(e)
	}
	head, e := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit")
	if e != nil || head != prior.Before.Head {
		t.Fatal("pending intent already applied", head, e)
	}
	original, e := f.last.Effects.Read()
	if e != nil {
		t.Fatal(e)
	}
	f.body += "\n- [ ] Implement revised pending semantics"
	f.implementationEffects = []fileEffect{{Kind: "modify", Path: "owned", Expected: value.Hash([]byte("original implementation\n")), ExpectedMode: 0644, Content: "updated implementation\n", Mode: 0644}}
	status, e = f.run(&tasks.Continuation{Retry: true})
	if e != nil || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status, e)
	}
	current, state, e := f.last.Workspace.ReconcileCommits(context.Background())
	if e != nil || state != "applied" || current.ID == prior.ID || current.Before.Head != prior.Before.Head || current.Implementation == nil || value.Equal(current.Implementation, prior.Implementation) {
		t.Fatal(state, current, e)
	}
	if f.calls[f.id+"/implementation"] != 2 || f.calls[f.id+"/commit-preparation"] != 2 {
		t.Fatal("pending reassessment reset/replayed native attempts", f.calls)
	}
	assertCommitRefreshHistory(t, f, original)
	retained, e := tasks.ValidateNativeReceipt(context.Background(), f.loc, f.id+"/implementation", prior.Implementation)
	if e != nil || !value.Equal(oldNative, retained) {
		t.Fatal("pending original native evidence changed", e)
	}
	raw, e := os.ReadFile(filepath.Join(f.last.Directory, "owned"))
	if e != nil || string(raw) != "updated implementation\n" {
		t.Fatal(string(raw), e)
	}
	raw, e = tasks.Git(context.Background(), f.last.Directory, "show", "HEAD:owned")
	if e != nil || string(raw) != "updated implementation\n" {
		t.Fatal("stale pending candidate applied", string(raw), e)
	}
}

func assertCommitRefreshHistory(t *testing.T, f *issueAlternativeFixture, original value.Map) {
	t.Helper()
	current, e := f.last.Effects.Read()
	if e != nil {
		t.Fatal(e)
	}
	oldBudget, e := tasks.ReviewBudget(value.Obj(value.Obj(original["runs"])[f.id]))
	if e != nil {
		t.Fatal(e)
	}
	budget, e := tasks.ReviewBudget(value.Obj(value.Obj(current["runs"])[f.id]))
	if e != nil || (value.Int(budget["used"]) <= value.Int(oldBudget["used"]) || budget["limit"] != oldBudget["limit"]) {
		t.Fatal("refresh reset consumed budget", oldBudget, budget, e)
	}
	t.Logf("retained budget before=%v after=%v native calls implementation=%d preparation=%d", oldBudget, budget, f.calls[f.id+"/implementation"], f.calls[f.id+"/commit-preparation"])
	for _, suffix := range []string{"/implementation", "/commit-preparation"} {
		key := tasks.Key(f.last.Effects.Subject, f.id+suffix, "dk-workflows-go:leaf", nil)
		// Preparation is a configured skill, while implementation is an anonymous leaf.
		if suffix == "/commit-preparation" {
			key = tasks.Key(f.last.Effects.Subject, f.id+suffix, "dk-workflows:dk-commit-message", nil)
		}
		old := value.Obj(value.Obj(original["entries"])[key])
		entry := value.Obj(value.Obj(current["entries"])[key])
		attempts := value.List(entry["attempts"])
		if old == nil || len(value.List(old["attempts"])) != 1 || len(attempts) != 2 || value.Obj(attempts[0])["capture"] == nil || value.Obj(attempts[0])["acceptance"] == nil {
			t.Fatal("refresh lost original attempt/capture/acceptance", suffix, entry)
		}
		saved, e := f.last.Effects.Saved(old)
		if e != nil || saved["status"] != "complete" {
			t.Fatal("refresh changed immutable primary", suffix, e)
		}
	}
}
