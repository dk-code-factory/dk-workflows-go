package workflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const externalFixtureSkill = "offline:standards"
const externalFixtureRepo = "github.com/o/r"
const externalFixturePR = "https://github.com/o/r/pull/1"

type externalFixtureService struct {
	mu        sync.Mutex
	mode      string
	starts    int
	terminal  int
	waiting   int
	submitted map[string][]byte
}

func (s *externalFixtureService) respond(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query := r.URL.Query()
	if r.Header.Get("Authorization") != "Bearer offline-example" || r.URL.Path != "/v1/reviews" ||
		query.Get("scope") != "o/r#1" || query.Get("skill") != externalFixtureSkill || query.Get("repository_host") != "github.com" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	reply := value.Map{"protocol": "dk-review-v1", "server": "offline", "skill": externalFixtureSkill, "version": "v1", "model": "external-model",
		"principal": "offline-user", "scope": "o/r#1", "repository_host": "github.com"}
	dispatch := query.Get("dispatch")
	if r.Method == http.MethodGet && dispatch == "" {
		reply["review"], reply["passes"] = s.mode != "missing capability", []any{}
		_ = json.NewEncoder(w).Encode(reply)
		return
	}
	if r.Method == http.MethodPost && dispatch != "" {
		s.starts++
		s.submitted[dispatch], _ = io.ReadAll(r.Body)
		// A lost start response does not authorize another POST.
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	raw := s.submitted[dispatch]
	if r.Method != http.MethodGet || raw == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	request, _ := value.Object(raw)
	reply["dispatch"], reply["request_sha256"], reply["handle"] = dispatch, value.Hash(raw), "review/"+dispatch
	for _, key := range []string{"repository", "pr", "head", "base", "target"} {
		reply[key] = request[key]
	}
	if s.mode == "running" {
		s.waiting++
		if s.waiting > 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		reply["state"] = "running"
		_ = json.NewEncoder(w).Encode(reply)
		return
	}
	s.terminal++
	findings := []any{}
	if s.mode == "finding" {
		findings = append(findings, value.Map{"title": "Unclear fallback", "path": "answer", "line": 1})
	}
	output, _ := value.Canonical(completionFixtureReport(value.Map{"complete": true, "findings": findings, "evidence": []any{}}))
	reply["state"], reply["output"], reply["output_sha256"], reply["terminal_receipt"], reply["passes"] =
		"completed", string(output), value.Hash(output), "result/"+dispatch, []any{}
	switch s.mode {
	case "wrong repository":
		reply["repository"] = "github.com/elsewhere/r"
	case "wrong head":
		reply["head"] = strings.Repeat("d", 40)
	case "missing receipt":
		delete(reply, "terminal_receipt")
	case "unsupported evidence":
		reply["passes"] = []any{value.Map{"role": "invented"}}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func (s *externalFixtureService) set(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = mode
}

func (s *externalFixtureService) count() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starts, s.terminal
}

func newExternalReviewFixture(t *testing.T, mode string, optional, sibling bool) (*lifecycleFixture, *externalFixtureService, *github.Pull) {
	t.Helper()
	f := newLifecycleFixture(t)
	ctx := context.Background()
	git := func(args ...string) string {
		t.Helper()
		data, err := tasks.Git(ctx, f.directory, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(data))
	}
	if err := storage.Atomic(filepath.Join(f.directory, "answer"), []byte("offline source\n")); err != nil {
		t.Fatal(err)
	}
	git("add", "answer")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "review base")
	base := git("rev-parse", "HEAD")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "review head")
	pull := &github.Pull{Host: "github.com", Repository: "o/r", URL: externalFixturePR, Number: 1, Head: git("rev-parse", "HEAD"), Base: base, BaseTip: base}
	service := &externalFixtureService{mode: mode, submitted: map[string][]byte{}}
	server := httptest.NewTLSServer(http.HandlerFunc(service.respond))
	t.Cleanup(server.Close)
	registry := filepath.Join(t.TempDir(), "integrations.json")
	record := value.Map{"version": 1, "connections": value.Map{"supported": value.Map{"provider": "plugin", "url": server.URL + "/v1/reviews",
		"token_env": "OFFLINE_REVIEW_TOKEN", "server": "offline", "plugin": externalFixtureSkill,
		"reviews": []any{value.Map{"host": "github.com", "scope": "o/r#1", "version": "v1", "model": "external-model", "roles": []any{"reviewer"}, "passes": []any{}}}}}}
	if err := storage.Write(registry, record); err != nil {
		t.Fatal(err)
	}
	f.configure = func(e *Engine, _ *ManagedWorker) {
		e.Repository, e.ExecutionIdentity = externalFixtureRepo, "offline review selection v1"
		e.Integrations = &integrations.Broker{Repository: externalFixtureRepo, Checkout: f.directory, Client: server.Client(), Lookup: func(key string) string {
			return map[string]string{"DK_WORKFLOWS_INTEGRATIONS_FILE": registry, "OFFLINE_REVIEW_TOKEN": "offline-example"}[key]
		}}
	}
	f.definition.Repository = externalFixtureRepo
	f.before = func(_ context.Context, r Request) (Request, error) {
		r.lifecycle = &github.LifecyclePin{Pull: *pull}
		return r, nil
	}
	f.requestOverride = func(r Request) Request {
		r.Invocation.Skill = "dk-workflows:dk-pr-reviewers-run"
		reviewers := []any{}
		if sibling {
			reviewers = append(reviewers, value.Map{"instructions": "Native review", "required": true})
		}
		reviewers = append(reviewers, value.Map{"skill": externalFixtureSkill, "instructions": "Review the selected change", "required": !optional,
			"integrations": []any{value.Map{"provider": "plugin", "connection": "supported", "operation": "review", "scope": "o/r#1"}}})
		r.Invocation.Options = value.Map{"reviewers": reviewers, "execution": "parallel", "max_parallel": 1}
		r.Inputs = value.Map{"controller-private": "must not be sent", "previous": []any{"private predecessor"}}
		if sibling {
			r.Inputs["task_bindings"] = value.Map{"1": value.Map{"paths": []any{"answer"}}}
		}
		return r
	}
	f.finishBlocked = true
	return f, service, pull
}

func TestConfiguredExternalReviewRecoversOriginalClaimAndReusesNativeSibling(t *testing.T) {
	t.Parallel()
	f, service, pull := newExternalReviewFixture(t, "running", false, true)
	out, err := f.run(tasks.Continuation{})
	if err == nil || out.Complete || !lifecycleTasks(t, out)[0].Complete {
		t.Fatal(out, err)
	}
	manifest, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	var original string
	for _, raw := range value.Obj(manifest["entries"]) {
		entry := value.Obj(raw)
		if marker := value.Obj(value.Obj(entry["claim"])["go_external_review"]); marker != nil {
			original = value.String(value.Obj(entry["claim"])["id"])
			if !value.Text(marker["handle"]) || len(value.List(entry["attempts"])) != 1 {
				t.Fatal(entry)
			}
		}
	}
	if original == "" {
		t.Fatal("external claim was lost", manifest)
	}
	service.set("complete")
	ctx := context.Background()
	originalHead := pull.Head
	if _, err := tasks.Git(ctx, f.directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "intervening published head"); err != nil {
		t.Fatal(err)
	}
	head, err := tasks.Git(ctx, f.directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pull.Head = strings.TrimSpace(string(head))
	out, err = f.resume(t, tasks.Continuation{Recover: original})
	if err == nil || out.Complete || lifecycleTasks(t, out)[1].currentReview {
		t.Fatal("original dispatch provided coverage for moved inputs", out, err)
	}
	if starts, terminal := service.count(); starts != 1 || terminal != 0 {
		t.Fatal("moved source admitted remote work or reread the original job", starts, terminal)
	}
	// Restore only this fixture's exact original inputs so targeted recovery
	// can prove the original dispatch still owns the same job.
	if _, err := tasks.Git(ctx, f.directory, "reset", "--hard", originalHead); err != nil {
		t.Fatal(err)
	}
	pull.Head = originalHead
	out, err = f.resume(t, tasks.Continuation{Recover: original})
	if err != nil || !out.Complete || !currentFixReview(out) || cleanIncomingReview([]Outcome{out}) != nil {
		t.Fatal(out, err)
	}
	children := lifecycleTasks(t, out)
	native, external := children[0], children[1]
	if !native.Reused || native.NativeEvidence["task_id"] == nil || native.Review["kind"] != "native" || native.Review["head"] != pull.Head ||
		native.Review["coverage"] != "current-head" || external.Review["coverage"] != "current-head" || external.NativeEvidence["kind"] != "external-review" ||
		external.NativeEvidence["reviewer"] != externalFixtureSkill || external.NativeEvidence["head"] != pull.Head ||
		external.Evidence != external.NativeEvidence["handle"] || f.counts[native.ID] != 1 || f.counts[external.ID] != 0 {
		t.Fatal(children, f.counts)
	}
	after, err := f.store.Read()
	if err != nil || !value.Equal(after["runs"], manifest["runs"]) {
		t.Fatal("review continuation charged another allowance", err)
	}
	for _, raw := range value.Obj(after["entries"]) {
		entry := value.Obj(raw)
		if len(value.List(entry["attempts"])) != 1 || entry["claim"] != nil {
			t.Fatal("review continuation replaced the original attempt", entry)
		}
	}
	replayed, err := f.resume(t, tasks.Continuation{})
	if err != nil || !replayed.Complete || !value.Equal(lifecycleTasks(t, replayed)[1].NativeEvidence, external.NativeEvidence) {
		t.Fatal(replayed, err)
	}
	if starts, terminal := service.count(); starts != 1 || terminal != 1 {
		t.Fatal("reran paid external work or reread original terminal", starts, terminal)
	}
	for _, raw := range service.submitted {
		request, err := value.Object(raw)
		if err != nil || request["repository"] != externalFixtureRepo || request["pr"] != externalFixturePR || request["head"] != pull.Head ||
			request["base"] != pull.Base || request["target"] != pull.BaseTip || request["instructions"] != "Review the selected change" ||
			!value.Equal(request["paths"], []any{"answer"}) ||
			strings.Contains(string(raw), "private") || strings.Contains(string(raw), f.directory) {
			t.Fatal(request, err)
		}
	}
}

func TestConfiguredExternalReviewReadinessRequiresSupportedTerminalEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"wrong repository", "wrong head", "missing receipt", "unsupported evidence", "missing capability"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, service, _ := newExternalReviewFixture(t, mode, false, false)
			out, err := f.run(tasks.Continuation{})
			if err == nil || out.Complete || currentFixReview(out) || cleanIncomingReview([]Outcome{out}) == nil {
				t.Fatal(out, err)
			}
			runtime := Runtime{Engine: &Engine{Lifecycle: f.control}}
			iteration := aggregate(f.id+"/iteration", lifecycleTasks(t, out))
			if _, err := runtime.readinessCheckpoints(context.Background(), iteration, f.id); err == nil {
				t.Fatal("unsupported terminal evidence reached the readiness checkpoint")
			}
			starts, _ := service.count()
			if mode == "missing capability" && starts != 0 || mode != "missing capability" && starts != 1 {
				t.Fatal("incorrect external admission", starts)
			}
		})
	}
	t.Run("omitted optional alone", func(t *testing.T) {
		f, _, _ := newExternalReviewFixture(t, "missing capability", true, false)
		out, err := f.run(tasks.Continuation{})
		if err != nil || !out.Complete || out.currentReview || currentFixReview(out) || cleanIncomingReview([]Outcome{out}) == nil {
			t.Fatal(out, err)
		}
	})
	t.Run("omitted optional with native sibling", func(t *testing.T) {
		f, _, _ := newExternalReviewFixture(t, "missing capability", true, true)
		out, err := f.run(tasks.Continuation{})
		if err != nil || !out.Complete || !currentFixReview(out) || cleanIncomingReview([]Outcome{out}) != nil {
			t.Fatal(out, err)
		}
		runtime := Runtime{Engine: &Engine{Lifecycle: f.control}}
		iteration := aggregate(f.id+"/iteration", lifecycleTasks(t, out))
		checkpoints, err := runtime.readinessCheckpoints(context.Background(), iteration, f.id)
		if err != nil || len(checkpoints) != 1 || checkpoints[f.id+"/0"] == nil {
			t.Fatal("optional omission obscured actual native coverage", checkpoints, err)
		}
	})
	t.Run("finding requires independent verification", func(t *testing.T) {
		f, _, _ := newExternalReviewFixture(t, "finding", false, false)
		out, err := f.run(tasks.Continuation{})
		findings := fixFindings(out)
		if err != nil || !out.Complete || !currentFixReview(out) || cleanIncomingReview([]Outcome{out}) == nil || len(findings) != 1 ||
			value.Obj(value.Obj(findings[0])["native"])["kind"] != "external-review" {
			t.Fatal(out, findings, err)
		}
	})
}

func TestConfiguredExternalReviewBoundaryResultsRemainHistorical(t *testing.T) {
	t.Parallel()
	f, service, pull := newExternalReviewFixture(t, "complete", false, false)
	configure := f.requestOverride
	f.requestOverride = func(r Request) Request {
		r = configure(r)
		value.Obj(value.List(r.Invocation.Options["reviewers"])[0])["schedule"] = "both"
		return r
	}
	out, err := f.run(tasks.Continuation{})
	if err != nil || !out.Complete || currentFixReview(out) || cleanIncomingReview([]Outcome{out}) == nil {
		t.Fatal(out, err)
	}
	phases := lifecycleTasks(t, out)
	start, end := lifecycleTasks(t, phases[0])[0], lifecycleTasks(t, phases[2])[0]
	original := pull.Head
	if start.Evidence == end.Evidence || start.Review["coverage"] != "historical" || end.Review["coverage"] != "historical" ||
		start.Review["head"] != original || end.Review["head"] != original {
		t.Fatal(start, end)
	}
	ctx := context.Background()
	if _, err := tasks.Git(ctx, f.directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "new published head"); err != nil {
		t.Fatal(err)
	}
	head, err := tasks.Git(ctx, f.directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pull.Head = strings.TrimSpace(string(head))
	out, err = f.resume(t, tasks.Continuation{})
	if err != nil || !out.Complete || currentFixReview(out) {
		t.Fatal(out, err)
	}
	replayed := lifecycleTasks(t, lifecycleTasks(t, out)[0])[0]
	if !replayed.Reused || replayed.Review["head"] != original || !value.Equal(replayed.Review, start.Review) {
		t.Fatal("historical evidence was relabeled for the new head", replayed)
	}
	if starts, terminal := service.count(); starts != 2 || terminal != 2 {
		t.Fatal("completed boundary reviewed again", starts, terminal)
	}
}

func TestConfiguredExternalReviewRefreshesThePublishedHead(t *testing.T) {
	t.Parallel()
	f, service, pull := newExternalReviewFixture(t, "complete", false, false)
	out, err := f.run(tasks.Continuation{})
	if err != nil || !out.Complete || !currentFixReview(out) {
		t.Fatal(out, err)
	}
	first := lifecycleTasks(t, out)[0]
	ctx := context.Background()
	if _, err := tasks.Git(ctx, f.directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "new published head"); err != nil {
		t.Fatal(err)
	}
	head, err := tasks.Git(ctx, f.directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pull.Head = strings.TrimSpace(string(head))
	out, err = f.resume(t, tasks.Continuation{})
	if err == nil || out.Complete || currentFixReview(out) {
		t.Fatal("old result established coverage after head movement", out, err)
	}
	out, err = f.resume(t, tasks.Continuation{Retry: true})
	if err != nil || !out.Complete || !currentFixReview(out) {
		t.Fatal(out, err)
	}
	second := lifecycleTasks(t, out)[0]
	if second.Reused || second.Evidence == first.Evidence || second.Review["head"] != pull.Head || second.Review["coverage"] != "current-head" {
		t.Fatal(first, second)
	}
	if starts, terminal := service.count(); starts != 2 || terminal != 2 {
		t.Fatal("authorized refresh did not create one new review", starts, terminal)
	}
}

func TestConfiguredReviewerCapabilityBlocksBeforeWorkspacePreparation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"external model", "native provider", "native skill", "wrong review scope"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, service, _ := newExternalReviewFixture(t, "complete", false, false)
			configure := f.configure
			preparation := 0
			f.configure = func(engine *Engine, managed *ManagedWorker) {
				configure(engine, managed)
				engine.BeforeWorkspace = func(_ context.Context, r Request) error {
					if strings.HasPrefix(r.ID, f.id+"/") {
						preparation++
					}
					return nil
				}
				if name == "native provider" || name == "native skill" {
					engine.Worker = &ManagedWorker{Worker: &SDKWorker{}, Store: managed.Store, Spec: managed.Spec, Start: managed.Start}
				}
			}
			request := f.requestOverride
			f.requestOverride = func(r Request) Request {
				r = request(r)
				call := value.Obj(value.List(r.Invocation.Options["reviewers"])[0])
				switch name {
				case "external model":
					call["agent"] = value.Map{"model": "unregistered-model"}
				case "native provider":
					delete(call, "skill")
					delete(call, "integrations")
					call["agent"] = value.Map{"model": "gemini-fixture"}
				case "native skill":
					delete(call, "integrations")
				case "wrong review scope":
					value.Obj(value.List(call["integrations"])[0])["scope"] = "o/r#2"
				}
				return r
			}
			out, err := f.run(tasks.Continuation{})
			started, _ := service.count()
			if err == nil || out.Complete || currentFixReview(out) || preparation != 0 || started != 0 {
				t.Fatal(out, err, preparation, started)
			}
			if name == "native skill" && !strings.Contains(err.Error(), "behavior is owned only for bundled skills") {
				t.Fatal("unregistered native skill escaped SDK preflight", err)
			}
		})
	}
}

func TestRetainedRequiredReviewerCannotBeRemovedOrDemoted(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"each_cycle", "start", "end", "both", "plan"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			f, service, _ := newExternalReviewFixture(t, "missing capability", false, true)
			template := f.requestOverride(f.request())
			selection := value.List(template.Invocation.Options["reviewers"])
			for _, raw := range selection {
				if phase != "plan" {
					value.Obj(raw)["schedule"] = phase
				}
			}
			var dependent value.Map
			if phase == "each_cycle" {
				dependent = value.Map{"instructions": "Wait for the bound external reviewer", "required": true}
				selection = append(selection, dependent)
			}
			const reviewer = "dk-workflows:dk-pr-reviewers-run"
			const fix = "dk-workflows:dk-pr-fix"
			planStage := value.Map{"skill": reviewer, "required": true}
			f.requestOverride = func(r Request) Request {
				r.Inputs = value.Map{}
				r.Invocation = config.Invocation{Skill: reviewer, Options: value.Map{"execution": "parallel", "max_parallel": 1}}
				if phase == "each_cycle" {
					r.Invocation.Options["execution"] = "sequential"
					r.Inputs["task_bindings"] = template.Inputs["task_bindings"]
					r.Inputs["task_dependencies"] = value.Map{"2": []any{"1"}}
				}
				if phase == "plan" {
					r.Invocation = config.Invocation{Skill: fix, Options: value.Map{"alternatives": value.Map{"enabled": false},
						"simplification": value.Map{"enabled": false}, "finalizers": []any{}}}
				}
				return r
			}
			path, err := (config.Loader{Locations: f.loc}).ScopePath("")
			if err != nil {
				t.Fatal(err)
			}
			configure := func(reviewers, stages []any) {
				t.Helper()
				defaults := value.Map{reviewer: value.Map{"options": value.Map{"reviewers": reviewers}}}
				if phase == "plan" {
					defaults[fix] = value.Map{"options": value.Map{"tasks": stages}}
				}
				if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": defaults}); err != nil {
					t.Fatal(err)
				}
			}
			configure(selection, []any{planStage})
			out, err := f.run(tasks.Continuation{})
			if err == nil || out.Complete {
				t.Fatal("initial required reviewer did not block", out, err)
			}
			if len(f.counts) != 1 {
				t.Fatal("independent native reviewer did not finish", f.counts)
			}
			demoted := value.Merge(value.Obj(selection[1]), value.Map{"required": false})
			for _, next := range [][]any{{selection[0], demoted}, {selection[0]}} {
				if dependent != nil {
					next = append(next, dependent)
				}
				configure(next, []any{planStage})
				out, err = f.resume(t, tasks.Continuation{})
				if err == nil || !strings.Contains(err.Error(), "retained required reviewer") || out.Complete ||
					cleanIncomingReview([]Outcome{out}) == nil || iterationObligationsSatisfied(out) {
					t.Fatal("original required reviewer was omitted", out, err)
				}
				find := func(id string) Outcome {
					var visit func(Outcome) Outcome
					visit = func(parent Outcome) Outcome {
						if parent.ID == id {
							return parent
						}
						children, _ := parent.Report["tasks"].([]Outcome)
						for _, child := range children {
							if found := visit(child); found.ID != "" {
								return found
							}
						}
						return Outcome{}
					}
					return visit(out)
				}
				if phase == "each_cycle" {
					sibling, blocked := find(f.id+"/0"), find(f.id+"/2")
					if !sibling.Complete || !sibling.Reused || blocked.Complete || !strings.Contains(blocked.Error, "blocked by dependency") {
						t.Fatal("bound omission rejected original native evidence or released its dependent", sibling, blocked, out)
					}
				}
				for id, calls := range f.counts {
					if calls != 1 {
						t.Fatal("completed native work repeated", id, calls)
					}
				}
			}
			if phase == "plan" {
				configure(selection, []any{value.Map{"instructions": "Cannot replace a required review stage", "role": "reviewer"}})
				out, err = f.resume(t, tasks.Continuation{})
				if err == nil || out.Complete || len(f.counts) != 1 {
					t.Fatal("removing the original review stage released or displaced its obligation", out, err, f.counts)
				}
			}
			if starts, _ := service.count(); starts != 0 {
				t.Fatal("unavailable or replaced external capability was started", starts)
			}
		})
	}
}
