package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type draftFixture struct {
	ready, draft         int
	lostReady, lostDraft bool
	events               []any
	afterReady           func() error
}

func enableDraftFixture(x *initialFixture) *draftFixture {
	x.f.manageReadiness = true
	f := &draftFixture{}
	base := x.f.apiOverride
	x.f.apiOverride = func() github.API {
		upstream := base()
		return issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if method != "POST" || path != "graphql" {
				return upstream.Call(ctx, method, path, body)
			}
			query := value.String(body["query"])
			if strings.Contains(query, "timelineItems(last:2,itemTypes:[READY_FOR_REVIEW_EVENT") {
				p, err := github.FetchPull(ctx, upstream, "github.com/o/r", "https://github.com/o/r/pull/9")
				if err != nil {
					return nil, err
				}
				events := append([]any{}, f.events...)
				if len(events) > 2 {
					events = events[len(events)-2:]
				}
				state := "OPEN"
				if p.Merged {
					state = "MERGED"
				} else if p.State == "closed" {
					state = "CLOSED"
				}
				pull := value.Map{"id": "fixture-pr", "url": p.URL, "isDraft": p.Draft, "headRefOid": p.Head, "baseRefOid": p.Base, "state": state, "timelineItems": value.Map{"nodes": events}}
				return value.Map{"data": value.Map{"viewer": value.Map{"databaseId": 7}, "repository": value.Map{"pullRequest": pull}}}, nil
			}
			for _, field := range []string{"markPullRequestReadyForReview", "convertPullRequestToDraft"} {
				if !strings.Contains(query, field+"(input:") {
					continue
				}
				vars := value.Obj(body["variables"])
				draft := field == "convertPullRequestToDraft"
				if vars["id"] != "fixture-pr" || !value.Text(vars["operation"]) || x.created["draft"] != !draft {
					return nil, errors.New("unexpected readiness mutation")
				}
				x.created["draft"] = draft
				kind := "ReadyForReviewEvent"
				lost := f.lostReady
				if draft {
					f.draft++
					lost = f.lostDraft
					kind = "ConvertToDraftEvent"
				} else {
					f.ready++
				}
				f.events = append(f.events, value.Map{"__typename": kind, "id": fmt.Sprint("event-", len(f.events)+1), "actor": value.Map{"databaseId": 7}})
				if !draft && f.afterReady != nil {
					if err := f.afterReady(); err != nil {
						return nil, err
					}
				}
				if lost {
					return nil, errors.New("fixture lost result after mutation")
				}
				return value.Map{"data": value.Map{field: value.Map{"clientMutationId": vars["operation"], "pullRequest": value.Map{"id": "fixture-pr", "isDraft": draft}}}}, nil
			}
			return upstream.Call(ctx, method, path, body)
		})
	}
	return f
}

func advanceDraftFixture(t *testing.T, x *initialFixture) string {
	t.Helper()
	ctx := context.Background()
	ref := "refs/heads/dk-workflows/" + x.f.id
	old, err := gitstate.Resolve(ctx, x.remote, ref, "commit")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := gitstate.Resolve(ctx, x.remote, old, "tree")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tasks.Git(ctx, x.remote, "-c", "user.name=External", "-c", "user.email=external@example.test", "commit-tree", tree, "-p", old, "-m", "external movement")
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(raw))
	if _, err := tasks.Git(ctx, x.remote, "update-ref", ref, head, old); err != nil {
		t.Fatal(err)
	}
	return head
}

func TestDevelopmentReadinessRecoversAndRedraftsOnExternalPush(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	routes := value.Obj(x.f.iterationOptions["routes"])
	fix := value.Obj(value.Obj(routes["own_pr"])["options"])
	native := value.List(fix["tasks"])[0]
	fix["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "required": true,
		"options": value.Map{"reviewers": []any{native, value.Map{"skill": "offline:missing", "required": false,
			"integrations": []any{value.Map{"provider": "plugin", "connection": "offline-missing", "operation": "review", "scope": "o/r#9"}}}}}}}
	draft := enableDraftFixture(x)
	draft.lostReady = true
	status, err := x.f.run(nil)
	if err != nil || draft.ready != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] == true ||
		iterationReport(status)["iteration_complete"] != true || x.f.calls[x.f.id+"/pr-iteration/own_pr/0/1"] != 0 {
		t.Fatal("optional reviewer omission blocked readiness or ran as a native leaf", status, err, draft)
	}
	old := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || draft.ready != 1 || x.f.lastDevelop.Report["ready"] != true || status["state"] != "succeeded" || !value.Equal(old, x.f.calls) {
		t.Fatal("original ready effect failed to reconcile", status, err, draft, x.f.calls)
	}
	draft.lostReady, draft.lostDraft = false, true
	ctx := context.Background()
	ref := "refs/heads/dk-workflows/" + x.f.id
	oldHead, err := gitstate.Resolve(ctx, x.remote, ref, "commit")
	if err != nil {
		t.Fatal(err)
	}
	const externalCode = "package first\nfunc externallyAdded() int { return answer() }\n"
	newHead, err := initialExternalCommit(&Runtime{Directory: x.remote}, oldHead, "external.go", externalCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(ctx, x.remote, "update-ref", ref, newHead, oldHead); err != nil {
		t.Fatal(err)
	}
	linkManager := x.f.manager()
	linked, linkErr := linkManager.LinkDevelopmentPR(ctx, x.f.id, "https://github.com/o/r/pull/9")
	closeIssueAlternativeManager(t, linkManager)
	report := iterationReport(linked)
	if linkErr != nil || report["ready_at_completion"] != true || report["ready"] != false ||
		report["readiness_observation"] != "stale" || value.Obj(linked["result"])["complete"] != false ||
		value.Obj(value.Obj(report["readiness"])["receipt"])["head"] != oldHead || draft.draft != 0 {
		t.Fatal("relink after external push must preserve only historical readiness", linkErr, report["ready"], report["readiness_observation"])
	}
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || draft.draft != 1 || x.created["draft"] != true || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("external head did not invalidate and redraft before a new cycle", status, err, draft)
	}
	status, err = x.f.run(&tasks.Continuation{})
	receipt := value.Obj(value.Obj(iterationReport(status)["readiness"])["receipt"])
	if err != nil || draft.ready != 2 || draft.draft != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] != true || receipt["head"] != newHead {
		t.Fatal("second iteration failed to establish exact current readiness", status, err, draft, receipt)
	}
	reviewID := x.f.id + "/pr-iteration/own_pr/0/0"
	source, err := os.ReadFile(filepath.Join(x.f.last.Directory, "external.go"))
	if err != nil || string(source) != externalCode || value.Obj(x.f.observed[reviewID]["inputs"])["head"] != newHead {
		t.Fatal("new readiness lost external source or reused historical review", string(source), x.f.observed[reviewID], err)
	}
	x.ci = func(head string) ([]any, []any, []any) {
		previousChecks, _, previousJobs := fixtureRound(head, 1, false)
		value.Obj(previousChecks[0])["conclusion"] = "success"
		value.Obj(previousJobs[0])["conclusion"] = "success"
		checks, runs, jobs := fixtureRound(head, 2, false)
		value.Obj(checks[0])["status"], value.Obj(checks[0])["conclusion"] = "in_progress", nil
		value.Obj(runs[0])["status"], value.Obj(runs[0])["conclusion"] = "in_progress", nil
		value.Obj(jobs[0])["status"], value.Obj(jobs[0])["conclusion"] = "in_progress", nil
		return append(previousChecks, checks...), runs, append(previousJobs, jobs...)
	}
	m := x.f.manager()
	status, err = m.StatusContext(ctx, x.f.id)
	replayed, replayErr := m.LinkDevelopmentPR(ctx, x.f.id, "https://github.com/o/r/pull/9")
	closeIssueAlternativeManager(t, m)
	projected := iterationReport(status)
	if replayErr != nil || !value.Equal(iterationReport(replayed), projected) {
		t.Fatal("link and status disagree on same-head readiness", replayErr)
	}
	if err != nil || projected["ready"] != nil || projected["ready_at_completion"] != true || projected["observed_pr_draft"] != false {
		t.Fatal("status conflated prior readiness with the current same-head pending attempt", projected, err)
	}
	x.apiMutation = func(_ string, path string) error {
		if strings.Contains(path, "/actions/runs") {
			return errors.New("temporary CI read failure")
		}
		return nil
	}
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || draft.draft != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("unavailable CI reads must suspend readiness without a draft transition", status, err, draft)
	}
	x.apiMutation = nil
	draft.lostDraft = true
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || draft.draft != 2 || x.created["draft"] != true || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("same-head pending rerun did not return the owned PR to draft", status, err, draft)
	}
}

func TestDevelopmentReadinessChecksPublishedLocalRepair(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "local")
	draft := enableDraftFixture(x)
	const rejected = "package first\nfunc answer() int { return 3 }\n"
	repairs := 0
	x.f.nativeCall = func(ctx context.Context, id string, _ agents.Request) error {
		if !strings.Contains(id, "/fix-repair/") || !strings.HasSuffix(id, "/implementation") {
			return nil
		}
		repairs++
		ref := "refs/heads/dk-workflows/" + x.f.id
		before, err := tasks.Git(ctx, x.remote, "show", ref+":first.go")
		if err != nil || string(before) != brokenAnswer {
			return fmt.Errorf("unvalidated bytes reached the published branch: %q, %v", before, err)
		}
		effect := &x.f.iterationEffects[0]
		if repairs == 1 {
			effect.Content = rejected
		} else {
			effect.Expected, effect.Content = value.Hash([]byte(rejected)), fixedAnswer
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || repairs != 2 || draft.ready != 1 || x.f.lastDevelop.Report["ready"] != true || x.created["draft"] != false {
		t.Fatal("failed candidate did not enter a later validated repair and ready transition", status, err, repairs, draft)
	}
	receipt := value.Obj(value.Obj(iterationReport(status)["readiness"])["receipt"])
	got, err := tasks.Git(context.Background(), x.remote, "show", value.String(receipt["head"])+":first.go")
	if err != nil || string(got) != fixedAnswer {
		t.Fatal("ready used a different tree than the corrected publication", string(got), err, receipt)
	}
	parent, err := tasks.Git(context.Background(), x.remote, "show", value.String(receipt["head"])+"^:first.go")
	if err != nil || string(parent) != brokenAnswer {
		t.Fatal("the rejected candidate became a published ancestor", string(parent), err)
	}
}

func TestDevelopmentReadinessHeadMovesDuringMarkReady(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	draft := enableDraftFixture(x)
	var newHead string
	draft.afterReady = func() error {
		newHead = advanceDraftFixture(t, x)
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || newHead == "" || draft.ready != 1 || draft.draft != 1 || x.created["draft"] != true || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("head movement during mutation did not return the PR to draft", status, err, draft)
	}
	draft.afterReady = nil
	status, err = x.f.run(&tasks.Continuation{})
	receipt := value.Obj(value.Obj(iterationReport(status)["readiness"])["receipt"])
	if err != nil || draft.ready != 2 || draft.draft != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] != true || receipt["head"] != newHead {
		t.Fatal("the competing head did not get its own ready transition", status, err, draft)
	}
}

func TestDevelopmentReadinessRequiresNewScopedAnswerAfterHeadChange(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	draft := enableDraftFixture(x)
	const quote = "Ask before marking this change ready."
	x.f.requestText = "Implement https://github.com/o/r/issues/7. Ask before implementation changes. " + quote
	x.f.additionalPolicies = []policies.Policy{{
		ID: "ready-first-file", Source: policies.Source{Kind: "request", Quote: quote}, Instruction: quote,
		Scope:          policies.Scope{Tasks: []string{"pr-iteration/readiness"}, Paths: []decisions.Selector{{Kind: "file", Path: "first.go"}}},
		Interpretation: "structured",
	}}
	pending := func() policies.Question {
		t.Helper()
		state, err := policies.Read(context.Background(), x.f.last.Engine.Lifecycle)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range state.Questions {
			if q.Purpose == "action" && q.Scope.Boundary == "ready" && q.Answer == nil {
				return q
			}
		}
		t.Fatal("current ready authority did not request a scoped answer")
		return policies.Question{}
	}
	status, err := x.f.run(nil)
	if err != nil || x.created["draft"] != true || draft.ready != 0 || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("readiness did not wait for original scoped authority", status, err, draft)
	}
	q := pending()
	m := x.f.manager()
	_, err = m.Answer(context.Background(), x.f.id, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I authorize marking this exact revision ready.", Interpretation: "authorize marking this exact revision ready", Permit: true})
	closeIssueAlternativeManager(t, m)
	if err != nil {
		t.Fatal(err)
	}
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || x.created["draft"] != false || draft.ready != 1 || x.f.lastDevelop.Report["ready"] != true {
		t.Fatal("the exact scoped answer did not authorize readiness", status, err, draft)
	}
	advanceDraftFixture(t, x)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || x.created["draft"] != true || draft.ready != 1 || draft.draft != 1 || x.f.lastDevelop.Report["ready"] == true {
		t.Fatal("the previous answer authorized a different revision", status, err, draft)
	}
	if next := pending(); next.ID == q.ID || next.Scope.Evidence == q.Scope.Evidence {
		t.Fatal("the new revision reused the original scoped question", next)
	}
}

func TestDevelopmentReadinessRedraftsStaleHeadWhileSetupBlocksWork(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	draft := enableDraftFixture(x)
	status, err := x.f.run(nil)
	if err != nil || x.created["draft"] != false || draft.ready != 1 || x.f.lastDevelop.Report["ready"] != true {
		t.Fatal("fixture did not establish original readiness", status["error"], err)
	}
	before := value.Clone(x.f.calls)
	scope, err := (config.Loader{Locations: x.f.loc}).ScopePath("github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := storage.Read(scope)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	const missingConnector = "fixture-required-connector"
	requirement := value.Map{"name": missingConnector, "kind": "capability", "required": true}
	extensions := value.Merge(value.Obj(settings["extensions"]), value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{requirement}}})
	if err = storage.Write(scope, value.Merge(settings, value.Map{"extensions": extensions})); err != nil {
		t.Fatal(err)
	}
	status, err = x.f.run(&tasks.Continuation{})
	report := value.Obj(value.Obj(status["result"])["report"])
	if err != nil || report["prerequisite"] != "setup" || !strings.Contains(fmt.Sprint(report["unresolved"]), missingConnector) ||
		x.created["draft"] != false || draft.draft != 0 || !value.Equal(before, x.f.calls) {
		t.Fatal("unresolved setup alone triggered a write without establishing stale source", report, err, draft)
	}
	advanceDraftFixture(t, x)
	for range 2 {
		status, err = x.f.run(&tasks.Continuation{})
		report := value.Obj(value.Obj(status["result"])["report"])
		if err != nil || status["error"] != nil || report["prerequisite"] != "setup" || !strings.Contains(fmt.Sprint(report["unresolved"]), missingConnector) ||
			x.created["draft"] != true || draft.draft != 1 || draft.ready != 1 || !value.Equal(before, x.f.calls) {
			t.Fatal("setup blocker did not limit stale readiness recovery to one re-draft", report, err, draft, x.f.calls)
		}
	}
}

func TestDevelopmentReadinessPreservesReadyOnPolicyReadFailure(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	draft := enableDraftFixture(x)
	if status, err := x.f.run(nil); err != nil || draft.ready != 1 || x.created["draft"] != false {
		t.Fatal("failed to establish readiness", status["error"], err)
	}
	const failure = "temporarily unavailable issue during readiness policy check"
	x.f.beforeDevelop = func(r *Runtime) {
		api := r.API
		checkedPermission := false
		r.API = issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			// The controller checks write permission after matching the proof,
			// then reloads the original issue for the current action policy.
			if path == "repos/o/r" {
				checkedPermission = true
			} else if checkedPermission && path == "repos/o/r/issues/7" {
				return nil, errors.New(failure)
			}
			return api.Call(ctx, method, path, body)
		})
	}
	status, err := x.f.run(&tasks.Continuation{})
	if err != nil || !strings.Contains(value.String(status["error"]), failure) || draft.draft != 0 || x.created["draft"] != false {
		t.Fatal("policy read failure changed readiness or was lost", draft.draft, status["error"], err)
	}
}
