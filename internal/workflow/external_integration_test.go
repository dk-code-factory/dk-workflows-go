package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type integrationLiveFixture struct {
	head, target, base, event, source, remote string
	onRead                                    func(string)
	refReads                                  map[string]int
}

func (f *integrationLiveFixture) api(_ context.Context, method, path string, _ value.Map) (any, error) {
	// Refresh exactly the ref consumed by this response. Repository permission,
	// status and unsupported routes do not consume either ref. All observation
	// hooks still run at the same boundary, after its current ref read.
	if f.remote != "" {
		read := func(ref string) (string, error) {
			if f.refReads != nil {
				f.refReads[ref]++
			}
			return gitstate.Resolve(context.Background(), f.remote, ref, "commit")
		}
		if path == "repos/o/r/pulls/1" || path == "repos/o/r/git/ref/heads/topic" || strings.Contains(path, "/check-runs?") {
			head, e := read("refs/heads/topic")
			if e != nil {
				return nil, e
			}
			f.head = head
		}
		if path == "repos/o/r/git/ref/heads/main" {
			target, e := read("refs/heads/main")
			if e != nil {
				return nil, e
			}
			f.target = target
		}
	}
	if f.onRead != nil {
		f.onRead(path)
	}
	if method != "GET" {
		return nil, errors.New("fixture forbids external writes")
	}
	if f.event == "unavailable" {
		return nil, errors.New("API unavailable")
	}
	switch path {
	case "repos/o/r/pulls/1":
		p := handlerPull(f.head)
		value.Obj(p["base"])["sha"] = f.base
		if f.event == "closed" {
			p["state"] = "closed"
		}
		if f.event == "merged" {
			p["state"] = "closed"
			p["merged"] = true
		}
		if f.event == "deleted" {
			value.Obj(p["head"])["repo"] = nil
		}
		return p, nil
	case "repos/o/r/git/ref/heads/topic":
		return value.Map{"object": value.Map{"sha": f.head}}, nil
	case "repos/o/r/git/ref/heads/main":
		return value.Map{"object": value.Map{"sha": f.target}}, nil
	case "repos/o/r":
		return value.Map{"default_branch": "main", "permissions": value.Map{"push": f.event != "permission"}}, nil
	}
	if strings.HasPrefix(path, "repos/o/r/pulls?state=all") {
		return []any{}, nil
	}
	if strings.Contains(path, "/check-runs?") {
		return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": f.head, "name": "test", "status": "completed", "conclusion": "success"}}}, nil
	}
	if strings.Contains(path, "/status?") {
		return value.Map{"total_count": 0, "statuses": []any{}}, nil
	}
	return nil, errors.New("unexpected route " + path)
}
func integrationRuntime(t *testing.T, shared ...storage.Locations) (*Runtime, *integrationLiveFixture, Request) {
	t.Helper()
	ctx := integrationTestContext(t)
	source := t.TempDir()
	git := func(args ...string) string {
		b, e := tasks.Git(ctx, source, args...)
		if e != nil {
			t.Fatal(args, e)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--quiet", "--initial-branch=main")
	for _, p := range []string{"a", "b", "foreign"} {
		if e := os.WriteFile(filepath.Join(source, p), []byte(p+"\n"), 0644); e != nil {
			t.Fatal(e)
		}
	}
	git("add", ".")
	git("-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Original")
	base := git("rev-parse", "HEAD")
	git("checkout", "--quiet", "-b", "topic")
	remote := filepath.Join(t.TempDir(), "remote.git")
	git("clone", "--quiet", "--bare", source, remote)
	loc := storage.Locations{Home: t.TempDir()}
	if len(shared) > 0 {
		loc = shared[0]
	}
	w, e := gitstate.PrepareWorkspace(ctx, loc, strings.Repeat("c", 32), source, value.Hash([]byte(t.Name())))
	if e != nil {
		t.Fatal(e)
	}
	info, e := w.Recover(ctx)
	if e != nil {
		t.Fatal(e)
	}
	git("config", "url.file://"+remote+".insteadOf", "https://github.com/o/r.git")
	f := &integrationLiveFixture{head: base, target: base, base: base, source: source, remote: remote}
	r := &Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}, Workspace: w, Directory: info.Directory, Locations: loc, API: decisionAPI(f.api), Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/1"}
	r.Bind()
	request := Request{ID: "original-task", Role: "implementation", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Instructions: "Implement the accepted request", Role: "implementation"}, Inputs: value.Map{}}
	return r, f, request
}
func integrationTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}
func integrationPush(t *testing.T, f *integrationLiveFixture, path, content string) {
	t.Helper()
	if err := pushIntegration(integrationTestContext(t), f, path, content); err != nil {
		t.Fatal(err)
	}
}
func pushIntegration(ctx context.Context, f *integrationLiveFixture, path, content string) error {
	if e := os.WriteFile(filepath.Join(f.source, path), []byte(content), 0644); e != nil {
		return e
	}
	for _, args := range [][]string{{"add", "--", path}, {"-c", "user.name=Foreign Author", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "External change\n\nSigned-off-by: Foreign Author <foreign@example.invalid>"}} {
		if _, e := tasks.Git(ctx, f.source, args...); e != nil {
			return e
		}
	}
	head, e := gitstate.Resolve(ctx, f.source, "HEAD", "commit")
	if e != nil {
		return e
	}
	branch, err := tasks.Git(ctx, f.source, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return err
	}
	if _, err = tasks.Git(ctx, f.source, "push", "--quiet", "file://"+f.remote, "HEAD:refs/heads/"+strings.TrimSpace(string(branch))); err != nil {
		return err
	}
	f.head = head
	return nil
}

func TestExternalIntegrationActualFourBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"editing", "ci", "publication", "mark-ready"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			pin, e := r.ObserveBoundary(ctx, boundary, request)
			if e != nil {
				t.Fatal(e)
			}
			integrationPush(t, f, "a", "external\n")
			e = r.CheckBoundary(ctx, boundary, pin, request)
			if e == nil || !strings.Contains(e.Error(), "head_changed") {
				t.Fatal("old head proof remained eligible", e)
			}
			head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
			if e != nil || head != f.head {
				t.Fatal("boundary did not integrate", head, f.head, e)
			}
			if _, e = r.ObserveBoundary(ctx, boundary, request); e != nil {
				t.Fatal(e)
			}
			if e = r.Workspace.Check(ctx, "publication"); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestExternalIntegrationLifecycleStopsBeforeMutation(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"closed", "merged", "deleted", "permission", "unavailable"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			old := f.head
			integrationPush(t, f, "a", "external\n")
			f.event = event
			if _, e := r.ObserveBoundary(ctx, "editing", request); e == nil {
				t.Fatal("lifecycle did not stop integration")
			}
			head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
			if e != nil || head != old {
				t.Fatal(head, e)
			}
			if b, _ := os.ReadFile(filepath.Join(r.Directory, "a")); string(b) != "a\n" {
				t.Fatal("stopped effect applied", string(b))
			}
		})
	}
}
func TestExternalIntegrationDivergedBaseAndRepeatedMovement(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	base := f.base
	integrationPush(t, f, "a", "external head\n")
	firstHead := f.head
	if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "b", "external base\n")
	f.target = f.head
	f.head = firstHead
	if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "topic"); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ObserveBoundary(ctx, "editing", request); e != nil {
		t.Fatal(e)
	}
	merge, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil || merge == firstHead || merge == f.target {
		t.Fatal(merge, e)
	}
	for _, parent := range []string{base, firstHead, f.target} {
		if _, e = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", parent, merge); e != nil {
			t.Fatal("history lost", parent, e)
		}
	}
	integrationPush(t, f, "foreign", "later external\n")
	if _, e = r.ObserveBoundary(ctx, "ci", request); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ObserveBoundary(ctx, "publication", request); e != nil {
		t.Fatal(e)
	}
	if e = r.Workspace.Check(ctx, "editing"); e != nil {
		t.Fatal(e)
	}
}

func TestExternalIntegrationExactSourcedGatesBeforeAllEffects(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	request.ID = tasks.ID()
	profile := policyFixture(t, r.Locations, r.Repository, "a", false)
	request.DecisionPolicies = profile
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
	integrationPush(t, f, "a", "external permitted\n")
	old, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
		t.Fatal("obvious compatible change bypassed sourced gate")
	}
	if head, _ := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); head != old {
		t.Fatal("gate ran after ref movement")
	}
	if count := permitActionQuestions(t, r); count != 3 {
		t.Fatal("apply/stage/commit need exact separate questions", count)
	}
	if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil {
		t.Fatal("exact sourced permits failed", e)
	}
	if head, _ := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); head != f.head {
		t.Fatal(head, f.head)
	}
	if _, e = r.ObserveBoundary(ctx, "mark-ready", request); e != nil {
		t.Fatal(e)
	}
	action := policies.Action{Boundary: "ready", Evidence: value.Hash([]byte("new exact head readiness")), Paths: []string{"a"}}
	if e = r.CheckDecisionAction(ctx, request, action); e == nil {
		t.Fatal("integration permit authorized readiness")
	}
}

func TestExternalIntegrationNativeConflictProposalIsBoundedAndGated(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	request.ID = tasks.ID()
	before, e := r.Workspace.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("owned alternative\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := gitstate.InspectWorkspace(ctx, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "a", "external alternative\n")
	profile := policyFixture(t, r.Locations, r.Repository, "a", false)
	request.DecisionPolicies = profile
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
	if e = r.Engine.Lifecycle.Admit(ctx, "original integration workflow"); e != nil {
		t.Fatal(e)
	}
	store, e := tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	runtimeFile := filepath.Join(t.TempDir(), "offline-runtime")
	if e = os.WriteFile(runtimeFile, []byte("offline integration SDK fixture\n"), 0444); e != nil {
		t.Fatal(e)
	}
	calls := 0
	sdk := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture"}
	sdk.OnResult = sdk.RecordResult
	sdk.ToolsContext = func(call context.Context, child Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(call, false, child)
	}
	sdk.Backend = leafBackend(func(call context.Context, native agents.Request) (agents.Response, error) {
		calls++
		for _, tool := range native.Agent.Tools {
			if tool.Name == "apply_file_effect" || tool.Name == "write_file" || strings.Contains(tool.Name, "git") {
				return agents.Response{}, fmt.Errorf("repair worker acquired controller effects: %s", tool.Name)
			}
		}
		index := strings.IndexByte(native.Prompt, '{')
		if index < 0 {
			return agents.Response{}, errors.New("missing SDK assignment")
		}
		payload, e := value.Object([]byte(native.Prompt[index:]))
		if e != nil {
			return agents.Response{}, e
		}
		supplied := value.Obj(value.Obj(payload["inputs"])["external_conflict"])
		if supplied == nil {
			return agents.Response{}, errors.New("missing original conflict")
		}
		for endpoint, want := range map[string]string{"base": "a\n", "ours": "owned alternative\n", "theirs": "external alternative\n"} {
			if value.Obj(supplied[endpoint])["content"] != want {
				return agents.Response{}, fmt.Errorf("original endpoint lost: %s", endpoint)
			}
		}
		raw, e := value.Canonical(completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"original conflict endpoints"}, "summary": "preserve both intentions", "resolution": value.Map{"content": "both intentions\n", "mode": 0644, "delete": false}}))
		return agents.Response{Text: string(raw)}, e
	})
	definition := LeafDefinition{Store: store, Directory: r.Directory, Config: r.Engine.Config, Repository: r.Repository, Execution: func(child Request) (value.Map, error) {
		return sdk.ExecutionIdentity(child, "offline-conflict-v1"), nil
	}}
	managed := &ManagedWorker{Store: store, Worker: sdk, Spec: func(call context.Context, child Request) (value.Map, error) {
		return definition.spec(call, child, runtimeFile)
	}, Start: tasks.StartOptions{Run: tasks.ID(), Cycle: tasks.ID()}}
	r.Engine.Worker = managed
	integrationDecisionWorker(r)
	if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
		t.Fatal("native correctness proposal bypassed permission")
	}
	if calls != 1 {
		t.Fatal("missing independently admitted native conflict child", calls, e)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Directory, "a")); string(b) != "owned alternative\n" {
		t.Fatal("proposal applied before permission", string(b))
	}
	state, e := policies.Read(ctx, r.Engine.Lifecycle)
	if e != nil {
		t.Fatal(e)
	}
	if len(state.Questions) != 3 {
		t.Fatal("missing phase questions", state.Reports())
	}
	if n := permitActionQuestions(t, r); n != 3 {
		t.Fatal(n)
	}
	retained, e := r.Workspace.ReconcileIntegration(ctx)
	if e != nil {
		t.Fatal(e)
	}
	prepared, e := r.Workspace.RetainedIntegration(retained.ID)
	if e != nil {
		t.Fatal(e)
	}
	proof := prepared.RepairProofs["a"]
	taskRoot, e := r.Locations.Path("tasks")
	if e != nil {
		t.Fatal(e)
	}
	originalPath := filepath.Join(taskRoot, "native-results", value.String(proof.Native["file"]))
	originalBytes, e := os.ReadFile(originalPath)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(originalPath); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
		t.Fatal("missing original repair receipt released integration")
	}
	if bytes, _ := os.ReadFile(filepath.Join(r.Directory, "a")); string(bytes) != "owned alternative\n" {
		t.Fatal("missing proof allowed source effect", string(bytes))
	}
	// Restore only this offline corruption fixture's exact original bytes.
	if e = os.WriteFile(originalPath, originalBytes, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("accepted proposal repeated native work", calls)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Directory, "a")); string(b) != "both intentions\n" {
		t.Fatal(string(b))
	}
	if b, e := tasks.Git(ctx, r.Directory, "show", "HEAD:a"); e != nil || string(b) != "external alternative\n" {
		t.Fatal("dirty repair was committed", string(b), e)
	}
	rows, e := store.Read()
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(rows)
	if !strings.Contains(string(raw), "external-integration") {
		t.Fatal("conflict native identity not retained")
	}
}

func TestExternalIntegrationCIWaitingReobservesAfterStaleCheckError(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	old := f.head
	request.Invocation = config.Invocation{Skill: "dk-workflows:dk-ci"}
	request.Inputs = value.Map{"head": old}
	moved := false
	f.onRead = func(path string) {
		if !moved && strings.Contains(path, "/check-runs?") {
			moved = true
			integrationPush(t, f, "a", "pushed during CI read\n")
		}
	}
	out, e := r.waitCI(ctx, request)
	if e == nil || out.Complete || !moved {
		t.Fatal(out, e, moved)
	}
	head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil || head != f.head || head == old {
		t.Fatal("CI stale read did not integrate current head", head, f.head, e)
	}
	request.Inputs["head"] = head
	if out, e = r.waitCI(ctx, request); e != nil || !out.Complete {
		t.Fatal("fresh actual-head CI failed", out, e)
	}
}

func TestExternalIntegrationSelectiveSiblingReuseAndDependentPause(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, _ := integrationRuntime(t)
	id := tasks.ID()
	control, e := tasks.CreateWorkflow(ctx, r.Locations, id, "")
	if e != nil {
		t.Fatal(e)
	}
	r.Engine.Lifecycle = control
	r.Engine.ExecutionIdentity = "same accepted permissions"
	calls := map[string]int{}
	r.Engine.Worker = workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		calls[child.ID]++
		return complete(child, value.Map{"summary": "scoped actual source evidence"}), nil
	})
	r.Engine.Freshness = func(call context.Context, child Request) (tasks.Capture, error) {
		paths := sourcePaths(child)
		if paths == nil {
			return tasks.Capture{}, errors.New("fixture requires exact source binding")
		}
		captured, e := tasks.CaptureSelectedSources(call, r.Directory, *paths, nil)
		return tasks.Capture{Key: value.Hash([]byte(child.ID)), Fingerprint: value.MustDigest(captured), Cacheable: true}, e
	}
	request := lifecyclePlan(id)
	request.Invocation.Options["tasks"] = []any{value.Map{"skill": "test:affected", "role": "verifier"}, value.Map{"skill": "test:dependent", "role": "verifier"}, value.Map{"skill": "test:independent", "role": "verifier"}}
	request.Inputs["task_bindings"] = value.Map{"0": value.Map{"paths": []any{"a"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"a"}, "inputs": []any{}}, "2": value.Map{"paths": []any{"b"}, "inputs": []any{}}}
	if out, e := r.Engine.Execute(ctx, request); e != nil || !out.Complete {
		t.Fatal(out, e)
	}
	for i := 0; i < 3; i++ {
		if calls[fmt.Sprintf("%s/%d", id, i)] != 1 {
			t.Fatal(calls)
		}
	}
	before := value.Map{}
	e = control.InspectPolicies(ctx, func(m value.Map) error { before = value.Clone(m).(value.Map); return nil })
	if e != nil {
		t.Fatal(e)
	}
	original := value.Clone(value.Obj(before["tasks"])[id+"/2"])
	integrationPush(t, f, "a", "compatible external push\n")
	if e = control.Resume(ctx); e != nil {
		t.Fatal(e)
	}
	if out, e := r.Engine.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request); e == nil || out.Complete {
		t.Fatal("affected analysis silently reused", out, e)
	}
	if calls[id+"/2"] != 1 || calls[id+"/0"] != 1 || calls[id+"/1"] != 1 {
		t.Fatal("repeated sibling or dependent work", calls)
	}
	after := value.Map{}
	e = control.InspectPolicies(ctx, func(m value.Map) error { after = value.Clone(m).(value.Map); return nil })
	if e != nil {
		t.Fatal(e)
	}
	if !value.Equal(original, value.Obj(after["tasks"])[id+"/2"]) {
		t.Fatal("eligible sibling checkpoint changed")
	}
}

func TestExternalIntegrationConflictKeepsIndependentTaskEligible(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, _ := integrationRuntime(t)
	id := tasks.ID()
	control, e := tasks.CreateWorkflow(ctx, r.Locations, id, "")
	if e != nil {
		t.Fatal(e)
	}
	r.Engine.Lifecycle = control
	r.Engine.ExecutionIdentity = "same accepted conflict workflow"
	calls := map[string]int{}
	r.Engine.Worker = workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		calls[child.ID]++
		return complete(child, value.Map{"summary": "independent source proof"}), nil
	})
	r.Engine.Freshness = func(call context.Context, child Request) (tasks.Capture, error) {
		paths := sourcePaths(child)
		if paths == nil {
			return tasks.Capture{}, errors.New("fixture requires bound sources")
		}
		selected, e := tasks.CaptureSelectedSources(call, r.Directory, *paths, nil)
		return tasks.Capture{Fingerprint: value.MustDigest(selected), Cacheable: true}, e
	}
	before, e := r.Workspace.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("owned conflict\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := gitstate.InspectWorkspace(ctx, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "a", "external conflict\n")
	request := lifecyclePlan(id)
	request.Invocation.Options["tasks"] = []any{value.Map{"skill": "test:affected", "role": "verifier"}, value.Map{"skill": "test:dependent", "role": "verifier"}, value.Map{"skill": "test:independent", "role": "verifier"}}
	request.Inputs["task_bindings"] = value.Map{"0": value.Map{"paths": []any{"a"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"a"}, "inputs": []any{}}, "2": value.Map{"paths": []any{"b"}, "inputs": []any{}}}
	out, e := r.Engine.Execute(ctx, request)
	if e == nil || out.Complete {
		t.Fatal("conflict unexpectedly complete", out, e)
	}
	if calls[id+"/0"] != 0 || calls[id+"/1"] != 0 || calls[id+"/2"] != 1 {
		t.Fatal("conflict blocked unrelated work or ran dependent", calls, out, e)
	}
	if e = control.Resume(ctx); e != nil {
		t.Fatal(e)
	}
	if out, e = r.Engine.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request); e == nil || out.Complete {
		t.Fatal(out, e)
	}
	if calls[id+"/2"] != 1 {
		t.Fatal("unchanged independent original was repeated", calls)
	}
}

func integrationDiverged(t *testing.T, shared ...storage.Locations) (*Runtime, *integrationLiveFixture, Request, string) {
	t.Helper()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t, shared...)
	integrationPush(t, f, "a", "external head\n")
	head := f.head
	if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "b", "external base\n")
	f.target = f.head
	f.head = head
	if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "topic"); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ObserveBoundary(ctx, "editing", request); e != nil {
		t.Fatal(e)
	}
	merged, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil || merged == head {
		t.Fatal(merged, e)
	}
	return r, f, request, merged
}

func TestExternalIntegrationPublicationLostResponseAndCurrentHeadCI(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request, merged := integrationDiverged(t)
	oldHead := f.head
	pushes := 0
	injectLostResponse := true
	r.integrationFault = func(point string) error {
		if point == "after-push" {
			pushes++
			if !injectLostResponse {
				return nil
			}
			return errors.New("lost reply after actual remote push")
		}
		return nil
	}
	if _, e := r.ObserveBoundary(ctx, "publication", request); e == nil {
		t.Fatal("lost publication reply became success")
	}
	remote, e := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
	if e != nil || remote != merged || remote == oldHead {
		t.Fatal(remote, e)
	}
	journal, e := publication.New(r.Locations, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	operations, e := journal.Operations(r.PR)
	if e != nil || len(operations) != 1 || operations[0]["status"] != "pending" {
		t.Fatal(operations, e)
	}
	response := value.Obj(operations[0]["response"])
	if response["state"] != "terminal" || value.Int(response["exit_code"]) != 0 || response["argv"] == nil || response["output_sha256"] == nil {
		t.Fatal("native push receipt lost on failure", response)
	}
	injectLostResponse = false
	if _, e = r.ObserveBoundary(ctx, "publication", request); e != nil {
		t.Fatal("read-only publication reconciliation failed", e)
	}
	if pushes != 1 {
		t.Fatal("uncertain publication replayed", pushes)
	}
	operations, e = journal.Operations(r.PR)
	if e != nil || len(operations) != 1 || operations[0]["status"] != "verified" {
		t.Fatal(operations, e)
	}
	ciRequest := request
	ciRequest.Invocation = config.Invocation{Skill: "dk-workflows:dk-ci"}
	ciRequest.Inputs = value.Map{"head": oldHead}
	if out, e := r.waitCI(ctx, ciRequest); e == nil || out.Complete {
		t.Fatal("old published-head CI certified integration", out, e)
	}
	ciRequest.Inputs["head"] = merged
	if out, e := r.waitCI(ctx, ciRequest); e != nil || !out.Complete {
		t.Fatal(out, e)
	}
	// Exercise the still-installed observer with another actual authorized
	// native push. A hidden resend during reconciliation would likewise count.
	if _, e = tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "b", "next external base after reconciliation\n")
	f.target, f.head = f.head, merged
	if _, e = tasks.Git(ctx, f.source, "checkout", "--quiet", "topic"); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ObserveBoundary(ctx, "publication", request); e != nil {
		t.Fatal("observer validation push", e)
	}
	if pushes != 2 {
		t.Fatal("active no-resend oracle missed an extra actual native call", pushes)
	}

}

func TestExternalIntegrationChangingHeadAfterUncertainPush(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request, merged := integrationDiverged(t)
	pushes := 0
	injectLostResponse := true
	r.integrationFault = func(point string) error {
		if point != "after-push" {
			return nil
		}
		pushes++
		if !injectLostResponse {
			return nil
		}
		if _, e := tasks.Git(ctx, f.source, "fetch", "--quiet", "file://"+f.remote, "refs/heads/topic"); e != nil {
			t.Fatal(e)
		}
		if _, e := tasks.Git(ctx, f.source, "merge", "--quiet", "--ff-only", "FETCH_HEAD"); e != nil {
			t.Fatal(e)
		}
		integrationPush(t, f, "later", "external after integration push\n")
		return errors.New("reply lost while another author advanced the branch")
	}
	if _, e := r.ObserveBoundary(ctx, "publication", request); e == nil {
		t.Fatal("changing-head reply became current readiness")
	}
	later, e := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
	if e != nil || later == merged {
		t.Fatal(later, e)
	}
	injectLostResponse = false
	if _, e = r.ObserveBoundary(ctx, "publication", request); e == nil {
		t.Fatal("historical integration receipt was used as current readiness")
	}
	journal, e := publication.New(r.Locations, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	operations, e := journal.Operations(r.PR)
	if e != nil || len(operations) != 1 || operations[0]["status"] != "verified" {
		t.Fatal("ancestry did not reconcile accepted push", operations, e)
	}
	if _, e = r.ObserveBoundary(ctx, "publication", request); e != nil {
		t.Fatal("new remote head did not integrate after original reconciliation", e)
	}
	head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil || head != later || pushes != 1 {
		t.Fatal(head, later, pushes, e)
	}
	if _, e = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", merged, later); e != nil {
		t.Fatal(e)
	}
}

func TestExternalIntegrationPushPermissionRemainsBinding(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request, merged := integrationDiverged(t)
	original := f.head
	request.Invocation.Options = value.Map{"permissions": value.Map{"push_commits": false}}
	if _, e := r.ObserveBoundary(ctx, "mark-ready", request); e == nil {
		t.Fatal("readiness bypassed denied push permission")
	}
	remote, e := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
	if e != nil || remote != original || remote == merged {
		t.Fatal(remote, e)
	}
	if head, _ := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); head != merged {
		t.Fatal("denied publication discarded integration", head)
	}
}

func TestExternalIntegrationManagerRestartRoutesForeignDirtThroughController(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	original, f, _ := integrationRuntime(t)
	loc := storage.Locations{Home: t.TempDir()}
	directory := ""
	calls := 0
	runner := func(call context.Context, id string, in plugin.Input) (value.Map, error) {
		calls++
		if in.WorkspaceSource != f.source || in.Directory == f.source {
			return nil, errors.New("manager lost original workspace identity")
		}
		directory = in.Directory
		workspace, e := gitstate.OpenWorkspace(loc, id, in.WorkspaceSource, in.WorkspaceIdentity)
		if e != nil {
			return nil, e
		}
		control, e := tasks.OpenWorkflow(loc, id, directory)
		if e != nil {
			return nil, e
		}
		if e = control.Admit(call, "original manager authority"); e != nil {
			return nil, e
		}
		runtime := &Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: original.Repository, Lifecycle: control}, Workspace: workspace, Locations: loc, Directory: directory, Repository: original.Repository, PR: in.PR, API: original.API}
		runtime.Bind()
		request := Request{ID: id, Role: "reviewer", Invocation: config.Invocation{Skill: in.Skill, Instructions: in.Request}, Inputs: in.Inputs, DecisionPolicies: in.SelectedPolicies, ValidationProfile: in.SelectedValidation}
		if _, e = runtime.ObserveBoundary(call, "editing", request); e != nil {
			return nil, e
		}
		if e = control.FinishRun(call, "blocked", []byte(`{"complete":false}`)); e != nil {
			return nil, e
		}
		return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
	}
	manager, e := plugin.New(ctx, loc, runner)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if e := manager.Close(cleanup); e != nil {
			t.Error(e)
		}
	}()
	accepted, e := manager.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-code-simplify", Request: "Inspect current source while preserving foreign work", Directory: f.source, PR: original.PR, ManagedWorkspace: true})
	if e != nil {
		t.Fatal(e)
	}
	id := value.String(accepted["id"])
	wait := func() {
		for {
			row, e := manager.Wait(ctx, id, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			state := value.String(row["state"])
			if state != "running" && state != "queued" {
				if state != "blocked" {
					t.Fatal(row)
				}
				return
			}
		}
	}
	wait()
	if calls != 1 {
		t.Fatal(calls)
	}
	if e = os.WriteFile(filepath.Join(directory, "foreign"), []byte("foreign staged\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Git(ctx, directory, "add", "foreign"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(directory, "foreign"), []byte("foreign unstaged\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(directory, "untracked"), []byte("foreign untracked\n"), 0600); e != nil {
		t.Fatal(e)
	}
	before, e := gitstate.InspectWorkspace(ctx, directory)
	if e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "a", "external across manager restart\n")
	sourceBefore, e := gitstate.InspectWorkspace(ctx, f.source)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = manager.Resume(ctx, id, tasks.Continuation{}); e != nil {
		t.Fatal(e)
	}
	wait()
	if calls != 2 {
		t.Fatal("manager blocked before live integration controller", calls)
	}
	after, e := gitstate.InspectWorkspace(ctx, directory)
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"foreign", "untracked"} {
		if !value.Equal(before.Files[path], after.Files[path]) || before.Staged[path] != after.Staged[path] {
			t.Fatal("manager lost foreign state", path)
		}
	}
	if after.Head != f.head {
		t.Fatal("manager did not integrate external head", after.Head, f.head)
	}
	sourceAfter, e := gitstate.InspectWorkspace(ctx, f.source)
	if e != nil || !value.Equal(sourceBefore, sourceAfter) {
		t.Fatal("controller modified original source checkout", e)
	}
}

func TestExternalIntegrationPreservedForeignCannotBecomeManagedWrite(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	fixture := newImplementationFixture(t)
	listing, e := tasks.Git(ctx, fixture.directory, "worktree", "list", "--porcelain")
	if e != nil {
		t.Fatal(e)
	}
	source := ""
	for _, line := range strings.Split(string(listing), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			source = strings.TrimPrefix(line, "worktree ")
			break
		}
	}
	if source == "" || source == fixture.directory {
		t.Fatal("missing real source worktree")
	}
	if e = os.WriteFile(filepath.Join(fixture.directory, "foreign"), []byte("foreign bytes\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(source, "modify.go"), []byte("external committed bytes\n"), 0644); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"add", "modify.go"}, {"-c", "user.name=Foreign", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "External source change"}} {
		if _, e = tasks.Git(ctx, source, args...); e != nil {
			t.Fatal(e)
		}
	}
	head, e := gitstate.Resolve(ctx, source, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	base, e := gitstate.Resolve(ctx, fixture.directory, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	plan, e := fixture.workspace.PlanIntegration(ctx, gitstate.IntegrationSource{Head: head, Target: base, Evidence: value.Hash([]byte("actual external fixture commits"))})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = fixture.workspace.ApplyIntegration(ctx, plan.ID, func(context.Context, gitstate.IntegrationPlan, string) error { return nil }, nil); e != nil {
		t.Fatal(e)
	}
	fixture.effects = []fileEffect{{Kind: "modify", Path: "foreign", Expected: value.Hash([]byte("foreign bytes\n")), ExpectedMode: 0600, Content: "overwrite foreign", Mode: 0600}}
	if out, e := fixture.executeContext(ctx); e == nil || out.Complete || !strings.Contains(e.Error(), "preserved foreign") {
		t.Fatal("preserved dirt gained managed ownership", out, e)
	}
	if bytes, _ := os.ReadFile(filepath.Join(fixture.directory, "foreign")); string(bytes) != "foreign bytes\n" {
		t.Fatal(string(bytes))
	}
	rows, e := fixture.store.SourceEdits("")
	if e != nil || len(rows) != 0 {
		t.Fatal("blocked foreign write entered effect journal", rows, e)
	}
}

func TestExternalIntegrationActiveSDKEditorKeepsUnchangedScopedGeneration(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"disjoint", "overlap", "unknown", "inner-before-intent", "inner-after-intent", "inner-after-accepted"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			fixture := newImplementationFixture(t)
			listing, e := tasks.Git(ctx, fixture.directory, "worktree", "list", "--porcelain")
			if e != nil {
				t.Fatal(e)
			}
			source := ""
			for _, line := range strings.Split(string(listing), "\n") {
				if strings.HasPrefix(line, "worktree ") {
					source = strings.TrimPrefix(line, "worktree ")
					break
				}
			}
			base, e := gitstate.Resolve(ctx, source, "HEAD", "commit")
			if e != nil {
				t.Fatal(e)
			}
			if _, e = tasks.Git(ctx, source, "branch", "topic", base); e != nil {
				t.Fatal(e)
			}
			branch, e := tasks.Git(ctx, source, "symbolic-ref", "--short", "HEAD")
			if e != nil {
				t.Fatal(e)
			}
			if strings.TrimSpace(string(branch)) != "main" {
				if _, e = tasks.Git(ctx, source, "branch", "-m", "main"); e != nil {
					t.Fatal(e)
				}
			}
			remote := filepath.Join(t.TempDir(), "remote.git")
			if _, e = tasks.Git(ctx, source, "clone", "--quiet", "--bare", source, remote); e != nil {
				t.Fatal(e)
			}
			if _, e = tasks.Git(ctx, source, "config", "url.file://"+remote+".insteadOf", "https://github.com/o/r.git"); e != nil {
				t.Fatal(e)
			}
			live := &integrationLiveFixture{source: source, remote: remote, head: base, target: base, base: base}
			runtime := fixture.runtime
			runtime.PR = "https://github.com/o/r/pull/1"
			runtime.API = decisionAPI(live.api)
			runtime.Engine = &Engine{Config: config.Loader{Locations: fixture.loc}, Repository: runtime.Repository}
			runtime.Bind()
			fixture.sdk.Repository = runtime.Repository
			paths := []string{"delete.go"}
			inputs := []string{}
			if scenario == "overlap" {
				paths = append(paths, "modify.go")
			}
			if scenario == "unknown" {
				inputs = nil
			}
			fixture.request.Binding = &StageBinding{Paths: &paths, Inputs: &inputs}
			fixture.request, e = runtime.RefreshStageContext(ctx, fixture.request)
			if e != nil {
				t.Fatal(e)
			}
			fixture.effects = []fileEffect{{Kind: "modify", Path: "delete.go", Expected: value.Hash([]byte("before\n")), ExpectedMode: 0644, Content: "accepted unchanged-task edit\n", Mode: 0644}}
			pushed := false
			fixture.beforeEffect = func(call context.Context, _ agents.Request, _ agents.Tool, _ fileEffect) error {
				if strings.HasPrefix(scenario, "inner-") {
					return nil
				}
				if !pushed {
					pushed = true
					return pushIntegration(call, live, "modify.go", "external during active editor\n")
				}
				return nil
			}
			fixture.fault = func(point string) error {
				wanted := map[string]string{"inner-before-intent": "before-authority", "inner-after-intent": "after-intent", "inner-after-accepted": "after-application"}[scenario]
				if point == wanted && !pushed {
					pushed = true
					return pushIntegration(ctx, live, "modify.go", "external during active editor\n")
				}
				return nil
			}
			out, e := fixture.executeContext(ctx)
			if scenario == "overlap" || scenario == "unknown" {
				if e == nil || out.Complete || fixture.calls != 1 || !pushed {
					t.Fatal("relevant/unknown editor accepted", out.Complete, e, fixture.calls, pushed)
				}
				bytes, readErr := os.ReadFile(filepath.Join(fixture.directory, "delete.go"))
				if readErr != nil || string(bytes) != "before\n" {
					t.Fatal(string(bytes), readErr)
				}
				rows, readErr := fixture.store.SourceEdits("")
				if readErr != nil || len(rows) != 0 {
					t.Fatal("blocked native effect entered journal", rows, readErr)
				}
				return
			}
			if e != nil || !out.Complete || fixture.calls != 1 || !pushed {
				t.Fatal("unchanged scoped editor was invalidated", out.Complete, e, fixture.calls, pushed)
			}
			for path, want := range map[string]string{"modify.go": "external during active editor\n", "delete.go": "accepted unchanged-task edit\n"} {
				bytes, e := os.ReadFile(filepath.Join(fixture.directory, path))
				if e != nil || string(bytes) != want {
					t.Fatal(path, string(bytes), e)
				}
			}
			rows, e := fixture.store.SourceEdits("")
			wantRows := 1
			if scenario == "inner-after-intent" {
				wantRows = 2
			}
			applied, notApplied := 0, 0
			for _, row := range rows {
				switch value.Obj(row["observation"])["disposition"] {
				case "applied":
					applied++
				case "not-applied":
					notApplied++
				}
			}
			if e != nil || len(rows) != wantRows || applied != 1 || notApplied != wantRows-1 {
				t.Fatal("native effects lost or replayed", len(rows), applied, notApplied, e)
			}
		})
	}
}

func integrationDecisionWorker(r *Runtime) {
	decisionBase := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Backend: leafBackend(func(_ context.Context, native agents.Request) (agents.Response, error) {
		payload, e := value.Object([]byte(native.Prompt))
		if e != nil {
			return agents.Response{}, e
		}
		report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"offline original pinned fixture source"}, "summary": "explicitly inspected bounded source"}
		switch value.String(payload["role"]) {
		case "repository-decision-plan-areas":
			report["areas"] = []any{}
		case "repository-decision-discover":
			report["candidates"] = []any{}
			report["boundaries"] = []any{}
		default:
			return agents.Response{}, fmt.Errorf("unexpected decision role %v", payload["role"])
		}
		raw, e := json.Marshal(report)
		return agents.Response{Text: string(raw)}, e
	})}
	r.DecisionWorker = &DecisionInvestigator{Base: decisionBase, Locations: r.Locations, Directory: r.Directory, API: r.API}
}

func TestExternalIntegrationIndependentSemanticGatesDoNotGrantPermission(t *testing.T) {
	t.Parallel()
	for _, applicability := range []string{"applicable", "not_applicable", "unknown"} {
		t.Run(applicability, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			request.ID = tasks.ID()
			profile := policyFixture(t, r.Locations, r.Repository, "a", false)
			profile.Bindings[0].Policy.Scope.Semantic = "changes externally visible behavior"
			request.DecisionPolicies = profile
			r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
			if e := r.Engine.Lifecycle.Admit(ctx, "original integration semantic workflow"); e != nil {
				t.Fatal(e)
			}
			integrationDecisionWorker(r)
			calls := 0
			worker := assessmentWorker(r, nil, false)
			worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				if e := checkAssessmentCapabilities(native); e != nil {
					return agents.Response{}, e
				}
				payload, e := value.Object([]byte(native.Prompt))
				if e != nil {
					return agents.Response{}, e
				}
				inputs := value.Obj(payload["inputs"])
				if value.Obj(inputs["proposed_changes"])["a"] != "external semantic effect\n" {
					return agents.Response{}, errors.New("semantic child lost original exact integration output")
				}
				calls++
				raw, e := json.Marshal(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"independent original source fixture"}, "summary": "assessed exact effect", "policy": inputs["policy_id"], "scope": inputs["scope"], "applicability": applicability, "reason": "Independent bounded review of original effect and governing rule"})
				return agents.Response{Text: completionFixtureJSON(string(raw))}, e
			})
			integrationPush(t, f, "a", "external semantic effect\n")
			old, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
			if e != nil {
				t.Fatal(e)
			}
			_, e = r.ObserveBoundary(ctx, "editing", request)
			if applicability == "not_applicable" {
				if e != nil || calls != 3 {
					t.Fatal("current independent exclusion failed", e, calls)
				}
				return
			}
			if e == nil || calls != 3 {
				t.Fatal("semantic result bypassed gate or native assignment missing", e, calls)
			}
			if head, _ := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); head != old {
				t.Fatal("semantic outcome moved ref before human permission")
			}
			if applicability == "applicable" {
				if n := permitActionQuestions(t, r); n != 3 {
					t.Fatal(n)
				}
				if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil || calls != 3 {
					t.Fatal("explicit permission failed or repeated semantic work", e, calls)
				}
			} else {
				if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil || calls != 3 {
					t.Fatal("unknown assessment replayed or became permission", e, calls)
				}
			}
		})
	}
}

func TestExternalIntegrationHeadChangesDuringApplyPreservesUncertainEffects(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	old, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	integrationPush(t, f, "a", "external initial\n")
	moved := false
	r.integrationFault = func(point string) error {
		if point == "after-file:a" && !moved {
			moved = true
			integrationPush(t, f, "b", "external newer\n")
		}
		return nil
	}
	if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil || !moved {
		t.Fatal("changing remote was accepted", e, moved)
	}
	for n := 0; n < 2; n++ {
		if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
			t.Fatal("uncertain file effect replayed")
		}
	}
	if head, _ := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); head != old {
		t.Fatal("uncertain attempt moved ref", head)
	}
	for path, want := range map[string]string{"a": "external initial\n", "b": "b\n"} {
		bytes, e := os.ReadFile(filepath.Join(r.Directory, path))
		if e != nil || string(bytes) != want {
			t.Fatal(path, string(bytes), e)
		}
	}
	result, e := r.Workspace.ReconcileIntegration(ctx)
	if e == nil || result.State != "uncertain" {
		t.Fatal(result, e)
	}
}

func TestExternalIntegrationEqualWorkingBytesStillGateIndexAndCommit(t *testing.T) {
	t.Parallel()
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprint(staged), func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			request.ID = tasks.ID()
			profile := policyFixture(t, r.Locations, r.Repository, "a", false)
			profile.Bindings[0].Policy.Scope.ChangeKinds = []string{"modify"}
			request.DecisionPolicies = profile
			r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
			before, e := r.Workspace.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("same external\n"), 0644); e != nil {
				t.Fatal(e)
			}
			if staged {
				if _, e = tasks.Git(ctx, r.Directory, "add", "a"); e != nil {
					t.Fatal(e)
				}
			}
			after, e := gitstate.InspectWorkspace(ctx, r.Directory)
			if e != nil {
				t.Fatal(e)
			}
			if e = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
				t.Fatal(e)
			}
			oldIndex, e := gitstate.SourceIndexEvidence(ctx, r.Directory)
			if e != nil {
				t.Fatal(e)
			}
			original, e := os.Stat(filepath.Join(r.Directory, "a"))
			if e != nil {
				t.Fatal(e)
			}
			integrationPush(t, f, "a", "same external\n")
			if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
				t.Fatal("equal working bytes bypassed stage/commit authority")
			}
			if current, e := gitstate.SourceIndexEvidence(ctx, r.Directory); e != nil || !value.Equal(current, oldIndex) {
				t.Fatal("gate followed index/ref effects", e)
			}
			state, e := policies.Read(ctx, r.Engine.Lifecycle)
			if e != nil {
				t.Fatal(e)
			}
			want := 2
			if staged {
				want = 1
			}
			if len(state.Questions) != want {
				t.Fatal("wrong phase permissions", len(state.Questions), want)
			}
			for _, q := range state.Questions {
				if q.Scope.Boundary != "stage" && q.Scope.Boundary != "commit" {
					t.Fatal(q.Scope.Boundary)
				}
			}
			if count := permitActionQuestions(t, r); count != want {
				t.Fatal(count)
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil {
				t.Fatal(e)
			}
			current, e := os.Stat(filepath.Join(r.Directory, "a"))
			if e != nil || !os.SameFile(original, current) {
				t.Fatal("unchanged working bytes replaced", e)
			}
			if head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit"); e != nil || head != f.head {
				t.Fatal(head, e)
			}
		})
	}
}

func integrationManagedRepairWorker(t *testing.T, r *Runtime, backend leafBackend) {
	t.Helper()
	store, e := tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if e != nil {
		t.Fatal(e)
	}
	runtimeFile := filepath.Join(t.TempDir(), "offline-multiphase-runtime")
	if e = os.WriteFile(runtimeFile, []byte("offline original multiphase runtime\n"), 0444); e != nil {
		t.Fatal(e)
	}
	sdk := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture", Backend: backend}
	sdk.OnResult = sdk.RecordResult
	sdk.ToolsContext = func(ctx context.Context, child Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, false, child)
	}
	definition := LeafDefinition{Store: store, Directory: r.Directory, Config: r.Engine.Config, Repository: r.Repository, Execution: func(child Request) (value.Map, error) {
		return sdk.ExecutionIdentity(child, "offline-multiphase-v1"), nil
	}}
	r.Engine.Worker = &ManagedWorker{Store: store, Worker: sdk, Spec: func(ctx context.Context, child Request) (value.Map, error) {
		return definition.spec(ctx, child, runtimeFile)
	}, Start: tasks.StartOptions{Run: tasks.ID(), Cycle: tasks.ID()}}
	integrationDecisionWorker(r)
}

func TestExternalIntegrationNativePhaseHistoryAndOriginalProofLoss(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"working-index", "head-target"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			base := f.base
			if scenario == "working-index" {
				before, e := r.Workspace.Snapshot(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("owned stage\n"), 0644); e != nil {
					t.Fatal(e)
				}
				if _, e = tasks.Git(ctx, r.Directory, "add", "a"); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("owned working\n"), 0644); e != nil {
					t.Fatal(e)
				}
				after, e := gitstate.InspectWorkspace(ctx, r.Directory)
				if e != nil {
					t.Fatal(e)
				}
				if e = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
					t.Fatal(e)
				}
				integrationPush(t, f, "a", "external\n")
			} else {
				if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); e != nil {
					t.Fatal(e)
				}
				integrationPush(t, f, "a", "committed ours\n")
				if _, e := r.ObserveBoundary(ctx, "editing", request); e != nil {
					t.Fatal(e)
				}
				if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "topic"); e != nil {
					t.Fatal(e)
				}
				integrationPush(t, f, "a", "committed head\n")
				if _, e := tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); e != nil {
					t.Fatal(e)
				}
				integrationPush(t, f, "a", "committed target\n")
			}
			calls := []string{}
			integrationManagedRepairWorker(t, r, leafBackend(func(call context.Context, native agents.Request) (agents.Response, error) {
				if e := checkAssessmentCapabilities(native); e != nil {
					return agents.Response{}, e
				}
				payload, e := integrationNativePayload(native)
				if e != nil {
					return agents.Response{}, e
				}
				original := value.Obj(value.Obj(payload["inputs"])["external_conflict"])
				phase := value.String(original["phase"])
				if phase == "" || value.Obj(original["base"])["blob"] == "" || value.Obj(original["ours"])["blob"] == "" || value.Obj(original["theirs"])["blob"] == "" {
					return agents.Response{}, errors.New("missing original multiphase endpoints")
				}
				calls = append(calls, phase)
				mode := uint32(0644)
				if phase == "working" {
					mode = 0600
				}
				raw, e := value.Canonical(completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"original phase endpoints"}, "summary": "independent phase repair", "resolution": value.Map{"content": "resolved " + phase + "\n", "mode": mode, "delete": false}}))
				return agents.Response{Text: string(raw)}, e
			}))
			if _, e := r.ObserveBoundary(ctx, "editing", request); e == nil || len(calls) != 1 {
				t.Fatal("second phase did not retain separate work", e, calls)
			}
			pending, e := r.Workspace.ReconcileIntegration(ctx)
			var conflict *gitstate.IntegrationConflictError
			if !errors.As(e, &conflict) {
				t.Fatal(e)
			}
			plan, e := r.Workspace.RetainedIntegration(pending.ID)
			if e != nil {
				t.Fatal(e)
			}
			originals, e := r.Workspace.IntegrationRepairs(plan)
			if e != nil || len(originals) != 1 {
				t.Fatal(len(originals), e)
			}
			var originalPath string
			var originalBytes []byte
			if scenario == "working-index" {
				root, e := r.Locations.Path("tasks")
				if e != nil {
					t.Fatal(e)
				}
				originalPath = filepath.Join(root, "native-results", value.String(originals[0].RepairProofs["a"].Native["file"]))
				originalBytes, e = os.ReadFile(originalPath)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.Remove(originalPath); e != nil {
					t.Fatal(e)
				}
				if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil || len(calls) != 2 {
					t.Fatal("earlier native proof was waived", e, calls)
				}
				if e = os.WriteFile(originalPath, originalBytes, 0600); e != nil {
					t.Fatal(e)
				}
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil || len(calls) != 2 {
				t.Fatal("phase repairs repeated or could not complete", e, calls)
			}
			want := []string{"working", "index"}
			if scenario == "head-target" {
				want = []string{"head", "target"}
			}
			if !value.Equal(calls, want) {
				t.Fatal(calls, want)
			}
			result, e := r.Workspace.ReconcileIntegration(ctx)
			if e != nil || result.State != "applied" {
				t.Fatal(result, e)
			}
			final, e := r.Workspace.RetainedIntegration(result.ID)
			if e != nil || len(final.RepairHistory) != 2 {
				t.Fatal(final.RepairHistory, e)
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil || len(calls) != 2 {
				t.Fatal("recovery repeated accepted native repair", e, calls)
			}
			for _, ancestor := range []string{base, final.Ours, final.Theirs, final.Target} {
				if _, e = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", ancestor, "HEAD"); e != nil {
					t.Fatal(ancestor, e)
				}
			}
		})
	}
}

func TestExternalIntegrationSupersededConflictAndResolvedNativeContinue(t *testing.T) {
	t.Parallel()
	for _, resolved := range []bool{false, true} {
		t.Run(fmt.Sprint(resolved), func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			before, e := r.Workspace.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("owned intent\n"), 0644); e != nil {
				t.Fatal(e)
			}
			after, e := gitstate.InspectWorkspace(ctx, r.Directory)
			if e != nil {
				t.Fatal(e)
			}
			if e = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
				t.Fatal(e)
			}
			integrationPush(t, f, "a", "first external\n")
			assignments := []string{}
			backend := leafBackend(func(call context.Context, native agents.Request) (agents.Response, error) {
				if e := checkAssessmentCapabilities(native); e != nil {
					return agents.Response{}, e
				}
				payload, e := integrationNativePayload(native)
				if e != nil {
					return agents.Response{}, e
				}
				assignments = append(assignments, value.String(payload["assignment"]))
				conflict := value.Obj(value.Obj(payload["inputs"])["external_conflict"])
				if value.Obj(conflict["ours"])["content"] != "owned intent\n" {
					return agents.Response{}, errors.New("new repair lost original owned intent")
				}
				raw, e := value.Canonical(completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"current original endpoints"}, "summary": "preserve current intentions", "resolution": value.Map{"content": "current merged intent\n", "mode": 0644, "delete": false}}))
				return agents.Response{Text: string(raw)}, e
			})
			if resolved {
				integrationManagedRepairWorker(t, r, backend)
				r.integrationFault = func(point string) error {
					if point == "after-repair" {
						return errors.New("interrupted after durable resolution")
					}
					return nil
				}
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e == nil {
				t.Fatal("initial pending repair unexpectedly complete")
			}
			old, e := r.Workspace.ReconcileIntegration(ctx)
			var originalConflict *gitstate.IntegrationConflictError
			if resolved {
				if e != nil || old.State != "resolved" {
					t.Fatal(old.State, e)
				}
			} else if !errors.As(e, &originalConflict) {
				t.Fatal(e)
			}
			original, e := r.Workspace.RetainedIntegration(old.ID)
			if e != nil {
				t.Fatal(e)
			}
			var nativePath string
			var nativeBytes []byte
			if resolved {
				proofs, e := r.Workspace.IntegrationRepairs(original)
				if e != nil {
					t.Fatal(e)
				}
				root, e := r.Locations.Path("tasks")
				if e != nil {
					t.Fatal(e)
				}
				nativePath = filepath.Join(root, "native-results", value.String(proofs[0].RepairProofs["a"].Native["file"]))
				nativeBytes, e = os.ReadFile(nativePath)
				if e != nil {
					t.Fatal(e)
				}
			}
			integrationPush(t, f, "a", "later external\n")
			r.integrationFault = nil
			if !resolved {
				integrationManagedRepairWorker(t, r, backend)
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil {
				t.Fatal("current repair could not progress after supersession", e)
			}
			want := 1
			if resolved {
				want = 2
			}
			if len(assignments) != want || want == 2 && assignments[0] == assignments[1] {
				t.Fatal("new evidence reused or repeated wrong native work", assignments)
			}
			if _, e = r.Workspace.RetainedIntegration(old.ID); e != nil {
				t.Fatal("superseded original no longer decodes", e)
			}
			if resolved {
				current, e := os.ReadFile(nativePath)
				if e != nil || string(current) != string(nativeBytes) {
					t.Fatal("supersession lost original accepted native output", e)
				}
			}
			if _, e = r.ObserveBoundary(ctx, "editing", request); e != nil || len(assignments) != want {
				t.Fatal("accepted current repair repeated", e, assignments)
			}
		})
	}
}

func integrationNativePayload(native agents.Request) (value.Map, error) {
	index := strings.IndexByte(native.Prompt, '{')
	if index < 0 {
		return nil, errors.New("missing original SDK assignment payload")
	}
	return value.Object([]byte(native.Prompt[index:]))
}

func TestExternalIntegrationPublicationExactRefLeaseRejectsDeletionAndMovement(t *testing.T) {
	t.Parallel()
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request, merged := integrationDiverged(t)
			expected := f.head
			pushes := 0
			changed := false
			r.integrationFault = func(point string) error {
				if point == "after-push" {
					pushes++
				}
				if point != "before-push" || changed {
					return nil
				}
				changed = true
				if deleted {
					_, err := tasks.Git(ctx, f.remote, "update-ref", "-d", "refs/heads/topic", expected)
					return err
				}
				return pushIntegration(ctx, f, "later", "compatible external movement during native window\n")
			}
			if _, err := r.ObserveBoundary(ctx, "publication", request); err == nil {
				t.Fatal("native-window remote change became publication success")
			}
			actual, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
			if deleted {
				if err == nil {
					t.Fatal("deleted branch recreated", actual)
				}
			} else if err != nil || actual != f.head || actual == merged || actual == expected {
				t.Fatal("external movement overwritten", actual, err)
			}
			journal, err := publication.New(r.Locations, r.Directory)
			if err != nil {
				t.Fatal(err)
			}
			operations, err := journal.Operations(r.PR)
			if err != nil || len(operations) != 1 || operations[0]["status"] == "verified" {
				t.Fatal("failed conditional push verified", operations, err)
			}
			response := value.Obj(operations[0]["response"])
			argv := value.List(response["argv"])
			lease := "--force-with-lease=refs/heads/topic:" + expected
			found := false
			for _, arg := range argv {
				found = found || arg == lease
			}
			if !found || response["state"] != "terminal" || value.Int(response["exit_code"]) == 0 {
				t.Fatal("exact native failure receipt missing", response)
			}
			original := value.Clone(operations[0]).(value.Map)
			if _, err = r.ObserveBoundary(ctx, "publication", request); deleted && err == nil || !deleted && err != nil {
				t.Fatal("conditional outcome did not preserve deletion/advance compatible head", err)
			}
			want := 2
			if deleted {
				want = 1
			}
			if pushes != want {
				t.Fatal("conditional rejection replayed old send or failed fresh publication", pushes)
			}
			old, err := journal.Load(value.String(original["operation"]))
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"intent", "request", "request_hash", "response"} {
				if !value.Equal(old[field], original[field]) {
					t.Fatal("retirement rewrote original", field)
				}
			}
			if !deleted {
				if old["status"] != "not_applied" {
					t.Fatal("rejected native outcome remained uncertain", old["status"])
				}
				actual, err = gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", merged, actual); err != nil {
					t.Fatal("candidate ancestry lost", err)
				}
				if _, err = r.ObserveBoundary(ctx, "publication", request); err != nil || pushes != 2 {
					t.Fatal("repeat reconciliation sent again", pushes, err)
				}
			}
			if deleted {
				if _, err = gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit"); err == nil {
					t.Fatal("reconciliation recreated absent branch")
				}
			}
		})
	}
}

func TestExternalIntegrationControllerPushRejectsUnknownOrNonDescendantExpectation(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, _, merged := integrationDiverged(t)
	for _, expected := range []string{"", strings.Repeat("0", 40), "unknown", strings.Repeat("a", 40), strings.Repeat("a", 64)} {
		if receipt, err := tasks.ControllerPush(ctx, r.Directory, "file://"+f.remote, merged, "refs/heads/topic", expected); err == nil || receipt != nil {
			t.Fatal("invalid expected ref dispatched", expected, err)
		}
	}
	if receipt, err := tasks.ControllerPush(ctx, r.Directory, "file://"+f.remote, f.base, "refs/heads/topic", f.head); err == nil || receipt != nil {
		t.Fatal("lease granted ancestry replacement", err)
	}
	if actual, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit"); err != nil || actual != f.head {
		t.Fatal("invalid operation changed remote", actual, err)
	}
}

func TestExternalIntegrationFormerOwnedForeignRemainsProtectedAtEveryBoundary(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	before, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("accepted owned bytes\n"), 0644); err != nil {
		t.Fatal(err)
	}
	after, err := gitstate.InspectWorkspace(ctx, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Workspace.AcceptOwned(ctx, before, after, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("foreign staged bytes\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(ctx, r.Directory, "add", "a"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "a"), []byte("foreign working bytes\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(r.Directory, "a"), 0600); err != nil {
		t.Fatal(err)
	}
	integrationPush(t, f, "b", "disjoint external commit\n")
	if _, err = r.ObserveBoundary(ctx, "editing", request); err != nil {
		t.Fatal("disjoint foreign work needlessly blocked", err)
	}
	preserved, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Workspace.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	native := 0
	integrationManagedRepairWorker(t, r, leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		native++
		return agents.Response{}, errors.New("foreign work dispatched native repair")
	}))
	integrationPush(t, f, "a", "overlapping external commit\n")
	for _, boundary := range []string{"editing", "ci", "publication", "mark-ready"} {
		if _, err = r.ObserveBoundary(ctx, boundary, request); err == nil || !strings.Contains(err.Error(), "foreign") {
			t.Fatal("foreign work admitted at boundary", boundary, err)
		}
		current, err := r.Workspace.Snapshot(ctx)
		if err != nil || !value.Equal(current, preserved) {
			t.Fatal("restrictive boundary changed working/index/ref/mode", boundary, err)
		}
	}
	if native != 0 {
		t.Fatal("foreign work consumed semantic allowance", native)
	}
}

// This retains the real failed-send stimulus and observer across a restarted
// runtime. No journal disposition is edited to make the positive route proceed.
func integrationRejectedPublication(t *testing.T, divergent bool, lostReply ...bool) (*Runtime, *integrationLiveFixture, Request, string, map[string]int, publication.Journal, value.Map) {
	t.Helper()
	ctx := integrationTestContext(t)
	r, f, request, merged := integrationDiverged(t)
	counts := map[string]int{}
	moved := false
	r.integrationFault = func(point string) error {
		if point == "after-push" {
			head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
			if err != nil {
				return err
			}
			counts[head]++
			if len(lostReply) > 0 && lostReply[0] {
				return errors.New("lost controller reply after rejected native send")
			}
		}
		if point != "before-push" || moved {
			return nil
		}
		moved = true
		if divergent {
			if _, err := tasks.Git(ctx, f.source, "checkout", "--quiet", "--detach", f.base); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(f.source, "later"), []byte("compatible divergent foreign successor\n"), 0644); err != nil {
				return err
			}
			for _, args := range [][]string{{"add", "later"}, {"-c", "user.name=Foreign Author", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "Compatible divergent branch\n\nSigned-off-by: Foreign Author <foreign@example.invalid>"}, {"push", "--quiet", "--force", "file://" + f.remote, "HEAD:refs/heads/topic"}} {
				if _, err := tasks.Git(ctx, f.source, args...); err != nil {
					return err
				}
			}
			// The outside writer replaces its ref; controller never does.
		} else if err := pushIntegration(ctx, f, "later", "compatible foreign successor\n"); err != nil {
			return err
		}
		if len(lostReply) > 1 && lostReply[1] {
			if _, err := tasks.Git(ctx, f.source, "checkout", "--quiet", "main"); err != nil {
				return err
			}
			if err := pushIntegration(ctx, f, "b", "new current base tip\n"); err != nil {
				return err
			}
			f.base, f.target = f.head, f.head
		}
		return nil
	}
	if _, err := r.ObserveBoundary(ctx, "publication", request); err == nil {
		t.Fatal("initial rejected lease became success")
	}
	j, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := j.Operations(r.PR)
	if err != nil || len(ops) != 1 || ops[0]["status"] != "pending" {
		t.Fatal("original rejection missing", err)
	}
	if counts[merged] != 1 {
		t.Fatal("original send count", counts[merged])
	}
	return r, f, request, merged, counts, j, value.Clone(ops[0]).(value.Map)
}

func TestExternalIntegrationRejectedPushAutomaticallyRefreshesAllBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"editing", "ci", "publication", "mark-ready"} {
		for _, divergent := range []bool{false, true} {
			t.Run(boundary+fmt.Sprint(divergent), func(t *testing.T) {
				t.Parallel()
				ctx := integrationTestContext(t)
				r, f, request, merged, counts, j, original := integrationRejectedPublication(t, divergent)
				foreign, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
				if err != nil {
					t.Fatal(err)
				}
				author, err := tasks.Git(ctx, r.Directory, "show", "-s", "--format=%an%n%ae%n%B", foreign)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(r.Directory, "foreign"), []byte("foreign staged\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if _, err = tasks.Git(ctx, r.Directory, "add", "foreign"); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(r.Directory, "foreign"), []byte("foreign unstaged\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err = os.Chmod(filepath.Join(r.Directory, "foreign"), 0600); err != nil {
					t.Fatal(err)
				}
				before, err := gitstate.InspectWorkspace(ctx, r.Directory)
				if err != nil {
					t.Fatal(err)
				}
				workspace, err := gitstate.OpenWorkspace(r.Locations, strings.Repeat("c", 32), f.source, value.Hash([]byte(t.Name())))
				if err != nil {
					t.Fatal(err)
				}
				// The fixture identity is set by this same subtest's native name.
				r.Workspace = workspace
				r.Engine = &Engine{Config: r.Engine.Config, Repository: r.Repository}
				r.Bind()
				observing := request
				if boundary == "editing" && !divergent {
					observing.ID = "eligible-scoped-sibling"
				}
				if _, err = r.ObserveBoundary(ctx, boundary, observing); err != nil {
					t.Fatal("compatible current head failed automatic progress", err)
				}
				if boundary == "editing" {
					if _, err = r.ObserveBoundary(ctx, "publication", request); err != nil {
						t.Fatal(err)
					}
				}
				current, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
				if err != nil || current == merged || current == foreign {
					t.Fatal("fresh integrated revision not published", err)
				}
				for _, ancestor := range []string{merged, foreign} {
					if _, err = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", ancestor, current); err != nil {
						t.Fatal("foreign ancestry lost", err)
					}
				}
				after, err := gitstate.InspectWorkspace(ctx, r.Directory)
				if err != nil || !value.Equal(after.Files["foreign"], before.Files["foreign"]) || after.Staged["foreign"] != before.Staged["foreign"] {
					t.Fatal("foreign work/index changed", err)
				}
				info, err := os.Stat(filepath.Join(r.Directory, "foreign"))
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("foreign mode lost", err)
				}
				retainedAuthor, err := tasks.Git(ctx, r.Directory, "show", "-s", "--format=%an%n%ae%n%B", foreign)
				if err != nil || string(retainedAuthor) != string(author) {
					t.Fatal("foreign author/trailers changed", err)
				}
				old, err := j.Load(value.String(original["operation"]))
				if err != nil || old["status"] != "not_applied" {
					t.Fatal("no-effect not durable", err)
				}
				for _, field := range []string{"intent", "request", "request_hash", "response"} {
					if !value.Equal(old[field], original[field]) {
						t.Fatal("original rejected operation rewritten", field)
					}
				}
				ops, err := j.Operations(r.PR)
				if err != nil || len(ops) != 2 {
					t.Fatal("fresh operation missing", err)
				}
				for _, op := range ops {
					if op["status"] == "verified" {
						req := value.Obj(op["request"])
						if value.Obj(req["expected"])["head"] != foreign || value.Obj(req["approved"])["task"] != request.ID {
							t.Fatal("fresh expectation/task authority lost")
						}
					}
				}
				for round := 0; round < 2; round++ {
					if _, err = r.ObserveBoundary(ctx, "mark-ready", request); err != nil {
						t.Fatal("repeat/restart not reusable", err)
					}
				}
				if counts[merged] != 1 || counts[current] != 1 || len(counts) != 2 {
					t.Fatal("obsolete send replayed", counts)
				}
				ci := request
				ci.Invocation = config.Invocation{Skill: "dk-workflows:dk-ci"}
				ci.Inputs = value.Map{"head": foreign}
				if out, err := r.waitCI(ctx, ci); err == nil || out.Complete {
					t.Fatal("stale head CI certified new revision")
				}
				ci.Inputs["head"] = current
				if out, err := r.waitCI(ctx, ci); err != nil || !out.Complete {
					t.Fatal("current published-head CI unavailable", err)
				}
			})
		}
	}
}

func TestExternalIntegrationRejectedPushKeepsAmbiguousReceiptsAndLifecycleRestrictive(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request, merged, counts, j, original := integrationRejectedPublication(t, false)
	path := value.String(original["operation"])
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mutations := []struct {
		name   string
		change func(value.Map)
	}{
		{"missing", func(m value.Map) { delete(m, "response") }},
		{"legacy", func(m value.Map) { delete(value.Obj(m["response"]), "controller_push_version") }},
		{"newer", func(m value.Map) { value.Obj(m["response"])["controller_push_version"] = 2 }},
		{"unknown", func(m value.Map) { value.Obj(m["response"])["unknown_disposition"] = "uncertain" }},
		{"exit", func(m value.Map) { value.Obj(m["response"])["exit_code"] = 2 }},
		{"lost_response", func(m value.Map) { value.Obj(m["response"])["post_send_error"] = "lost response after native window" }},
		{"hash", func(m value.Map) { value.Obj(m["response"])["output_sha256"] = value.Hash([]byte("different output")) }},
		{"truncated", func(m value.Map) { value.Obj(m["response"])["output_truncated"] = true }},
		{"stderr_loss", func(m value.Map) { delete(value.Obj(m["response"]), "stderr_base64") }},
		{"argv", func(m value.Map) { value.Obj(m["response"])["argv"] = []any{"git", "push"} }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			changed := value.Clone(original).(value.Map)
			delete(changed, "operation")
			tc.change(changed)
			if err := storage.Write(path, changed); err != nil {
				t.Fatal(err)
			}
			if _, err := r.ObserveBoundary(ctx, "publication", request); err == nil {
				t.Fatal("ambiguous receipt retired as no-effect")
			}
			retained, err := j.Load(path)
			if err != nil || retained["status"] != "pending" {
				t.Fatal("ambiguous outcome left pending state", err)
			}
			if counts[merged] != 1 || len(counts) != 1 {
				t.Fatal("uncertain native replay", counts)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, event := range []string{"closed", "merged", "permission", "unavailable"} {
		t.Run(event, func(t *testing.T) {
			f.event = event
			if _, err := r.ObserveBoundary(ctx, "publication", request); err == nil {
				t.Fatal("unavailable lifecycle advanced rejected publication")
			}
			f.event = ""
			retained, err := j.Load(path)
			if err != nil || retained["status"] != "pending" || counts[merged] != 1 {
				t.Fatal("unavailable authority changed pending original", err)
			}
		})
	}
	if _, err = r.ObserveBoundary(ctx, "publication", request); err != nil {
		t.Fatal("restoring exact original proof did not permit fresh progress", err)
	}
	retired, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	missing := value.Clone(original).(value.Map)
	delete(missing, "operation")
	missing["status"] = "not_applied"
	missing["no_effect"] = value.Map{"version": 1, "digest": value.Hash([]byte("not the original seal"))}
	if err = storage.Write(path, missing); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ObserveBoundary(ctx, "publication", request); err == nil {
		t.Fatal("lost no-effect proof allowed later preparation")
	}
	if err = os.WriteFile(path, retired, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ObserveBoundary(ctx, "publication", request); err != nil {
		t.Fatal(err)
	}
	if counts[merged] != 1 || len(counts) != 2 {
		t.Fatal("proof restoration replayed obsolete send", counts)
	}
}

func TestExternalIntegrationRejectedPushFreshPublicationConsumesCurrentPermission(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request, merged, counts, j, original := integrationRejectedPublication(t, false)
	remote, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
	if err != nil {
		t.Fatal(err)
	}
	blocked := request
	blocked.Invocation.Options = value.Map{"permissions": value.Map{"push_commits": false}}
	if _, err = r.ObserveBoundary(ctx, "publication", blocked); err == nil {
		t.Fatal("known rejection waived current push permission")
	}
	if current, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit"); err != nil || current != remote || counts[merged] != 1 || len(counts) != 1 {
		t.Fatal("permission denial changed remote", err)
	}
	old, err := j.Load(value.String(original["operation"]))
	if err != nil || old["status"] != "not_applied" {
		t.Fatal("no-effect outcome lost", err)
	}
	if _, err = r.ObserveBoundary(ctx, "publication", request); err != nil {
		t.Fatal("current original permit did not resume fresh operation", err)
	}
	if counts[merged] != 1 || len(counts) != 2 {
		t.Fatal("fresh permission replayed original native", counts)
	}
}

func TestExternalIntegrationRejectedNativeWithLostControllerReplyRemainsUncertain(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, _, request, merged, counts, j, original := integrationRejectedPublication(t, false, true)
	if value.Obj(original["response"])["post_send_error"] == nil {
		t.Fatal("actual post-send loss not retained")
	}
	for round := 0; round < 2; round++ {
		if _, err := r.ObserveBoundary(ctx, "publication", request); err == nil {
			t.Fatal("ambiguous post-send reply became no-effect")
		}
	}
	old, err := j.Load(value.String(original["operation"]))
	if err != nil || old["status"] != "pending" || !value.Equal(old["response"], original["response"]) || counts[merged] != 1 || len(counts) != 1 {
		t.Fatal("ambiguous outcome replayed or original changed", err)
	}
}

func TestExternalIntegrationRejectedPushRefreshesConcurrentBaseMovement(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	// The second fixture option advances the real base ref in the same native
	// window as the head, and exposes its current PR base/target identities.
	r, f, request, merged, counts, j, original := integrationRejectedPublication(t, false, false, true)
	target := f.target
	if _, err := r.ObserveBoundary(ctx, "publication", request); err != nil {
		t.Fatal("proven rejection blocked compatible base/head movement", err)
	}
	current, err := gitstate.Resolve(ctx, f.remote, "refs/heads/topic", "commit")
	if err != nil {
		t.Fatal(err)
	}
	for _, ancestor := range []string{merged, target} {
		if _, err = tasks.Git(ctx, r.Directory, "merge-base", "--is-ancestor", ancestor, current); err != nil {
			t.Fatal("base/head ancestry lost", err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(r.Directory, "b")); err != nil || string(data) != "new current base tip\n" {
		t.Fatal("new base tree not integrated", err)
	}
	old, err := j.Load(value.String(original["operation"]))
	if err != nil || old["status"] != "not_applied" || !value.Equal(old["request"], original["request"]) || counts[merged] != 1 || counts[current] != 1 {
		t.Fatal("base refresh rewrote or resent original", err)
	}
	if _, err = r.ObserveBoundary(ctx, "mark-ready", request); err != nil || len(counts) != 2 {
		t.Fatal("base refresh repeated publication", err)
	}
}

func TestExternalIntegrationTrackedTopologyFourBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"editing", "ci", "publication", "mark-ready"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := integrationTestContext(t)
			r, f, request := integrationRuntime(t)
			if boundary == "editing" {
				request.ID = tasks.ID()
				request.DecisionPolicies = policyFixture(t, r.Locations, r.Repository, "a", false)
				r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
				if err := r.Engine.Lifecycle.Admit(ctx, "original topology workflow"); err != nil {
					t.Fatal(err)
				}
				integrationDecisionWorker(r)
			}
			git := func(args ...string) string {
				t.Helper()
				raw, err := tasks.Git(ctx, f.source, args...)
				if err != nil {
					t.Fatal(args, err)
				}
				return strings.TrimSpace(string(raw))
			}
			publish := func() {
				t.Helper()
				git("add", ".")
				git("-c", "user.name=Foreign Author", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "External topology\n\nSigned-off-by: Foreign Author <foreign@example.invalid>")
				git("push", "--quiet", "file://"+f.remote, "HEAD:refs/heads/topic")
			}
			// Two consecutive observations exercise both directions in each actual route.
			for _, reverse := range []bool{false, true} {
				pin, err := r.ObserveBoundary(ctx, boundary, request)
				if err != nil {
					t.Fatal(err)
				}
				if reverse {
					git("rm", "-r", "a")
					if err = os.WriteFile(filepath.Join(f.source, "a"), []byte("replacement file\n"), 0644); err != nil {
						t.Fatal(err)
					}
				} else {
					git("rm", "a")
					if err = os.MkdirAll(filepath.Join(f.source, "a", "nested"), 0755); err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(filepath.Join(f.source, "a", "nested", "b"), []byte("replacement nested\n"), 0644); err != nil {
						t.Fatal(err)
					}
				}
				publish()
				err = r.CheckBoundary(ctx, boundary, pin, request)
				if boundary == "editing" {
					if err == nil {
						t.Fatal("topology bypassed current permission")
					}
					if n := permitActionQuestions(t, r); n != 3 {
						t.Fatal("missing topology phase permission", reverse, n, err)
					}
					err = r.CheckBoundary(ctx, boundary, pin, request)
				}
				if err == nil || !strings.Contains(err.Error(), "head_changed") {
					t.Fatal("old evidence or compatible integration failure", reverse, err)
				}
				if _, err = r.ObserveBoundary(ctx, boundary, request); err != nil {
					t.Fatal("current boundary did not progress", reverse, err)
				}
				head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
				if err != nil || head != f.head {
					t.Fatal(head, f.head, err)
				}
				if err = r.Workspace.Check(ctx, "publication"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestExternalIntegrationFixtureReadsEachConsumedRef(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	_, f, _ := integrationRuntime(t)
	f.refReads = map[string]int{}
	calls := []string{}
	f.onRead = func(path string) { calls = append(calls, path) }
	for _, path := range []string{"repos/o/r", "repos/o/r/pulls?state=all", "repos/o/r/commits/old/status?per_page=100"} {
		if _, e := f.api(ctx, "GET", path, nil); e != nil {
			t.Fatal(e)
		}
	}
	if len(f.refReads) != 0 || len(calls) != 3 {
		t.Fatal("unconsumed ref work or lost observation stimulus", f.refReads, calls)
	}
	integrationPush(t, f, "a", "current first head\n")
	first := f.head
	pull, e := f.api(ctx, "GET", "repos/o/r/pulls/1", nil)
	if e != nil || value.Obj(value.Obj(pull)["head"])["sha"] != first {
		t.Fatal("pull consumed cached head", e)
	}
	integrationPush(t, f, "b", "current second head\n")
	second := f.head
	ref, e := f.api(ctx, "GET", "repos/o/r/git/ref/heads/topic", nil)
	if e != nil || value.Obj(value.Obj(ref)["object"])["sha"] != second || second == first {
		t.Fatal("ref consumed cached head", e)
	}
	if _, e = f.api(ctx, "GET", "repos/o/r/git/ref/heads/main", nil); e != nil {
		t.Fatal(e)
	}
	if f.refReads["refs/heads/topic"] != 2 || f.refReads["refs/heads/main"] != 1 || len(calls) != 6 {
		t.Fatal("exact consumed refs/hooks lost", f.refReads, calls)
	}
}

func TestExternalIntegrationDeferredAssessmentBlocksAllEffects(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	request.ID = tasks.ID()
	profile := policyFixture(t, r.Locations, r.Repository, "a", false)
	profile.Bindings[0].Policy.Scope.Semantic = "changes externally visible behavior"
	request.DecisionPolicies = profile
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
	if err := r.Engine.Lifecycle.Admit(ctx, "integration with active editor"); err != nil {
		t.Fatal(err)
	}
	before, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	integrationPush(t, f, "a", "remote edit\n")
	reservation := &nativeReservation{}
	ctx = context.WithValue(ctx, nativeCapacityKey{}, reservation)
	if _, err := r.ObserveBoundary(ctx, "editing", request); err == nil || reservation.deferred == nil {
		t.Fatal("expected blocked integration and queued assessment", err)
	}
	if after, err := r.Workspace.Snapshot(ctx); err != nil || !value.Equal(before, after) {
		t.Fatal("deferred policy changed checkout", err)
	}
}

func TestExternalIntegrationConflictResolutionValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		content       string
		mode          int
		delete, valid bool
	}{
		{"", 0, true, true}, {"", 0644, false, true}, {"text", 0755, false, true},
		{"text", 0, true, false}, {"", 0644, true, false}, {"text", 0, false, false},
	} {
		report := value.Map{"resolution": value.Map{"content": tc.content, "mode": tc.mode, "delete": tc.delete}}
		if err := validateConflictResolution(report); (err == nil) != tc.valid {
			t.Fatal("unexpected resolution validation", tc, err)
		}
	}
}
