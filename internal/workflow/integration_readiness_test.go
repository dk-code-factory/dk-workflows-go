package workflow

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentReadinessRedraftsOnConfirmedIntegrationDrift(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.observationTimeout = 2 * time.Minute
	draft := enableDraftFixture(x)
	x.f.iterationOptions = developmentIterationOptions([]any{[]any{
		value.Map{"instructions": "Review code against the registered issue.", "role": "reviewer", "integrations": []config.IntegrationRequirement{integrationFixtureRequirement()}},
		value.Map{"instructions": "Independently review the published code.", "role": "reviewer"},
	}}, []any{value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"timeout_seconds": 30, "poll_interval_seconds": 1}}})

	source := &integrationGitHub{}
	var failedRead atomic.Int32
	x.f.beforeDevelop = func(r *Runtime) {
		r.Engine.Integrations = &integrations.Broker{
			Repository: r.Repository,
			GitHub: issueAlternativeAPI(func(ctx context.Context, _, path string, _ value.Map) (any, error) {
				if code := failedRead.Load(); code != 0 {
					return nil, &github.IntegrationStatus{Code: int(code)}
				}
				return source.ReadIntegration(ctx, path)
			}),
		}
	}

	status, err := x.f.run(nil)
	if err != nil || status["state"] != "succeeded" || draft.ready != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] != true {
		t.Fatalf("the controller did not establish initial readiness: ready=%d, error=%v, result=%v", draft.ready, err, status["error"])
	}
	ctx := context.Background()
	ref := "refs/heads/dk-workflows/" + x.f.id
	head, err := gitstate.Resolve(ctx, x.remote, ref, "commit")
	if err != nil {
		t.Fatal(err)
	}
	originalCalls := value.Clone(x.f.calls)
	root := x.f.id + "/pr-iteration/own_pr/"
	ciCheckpoint := func() value.Map {
		t.Helper()
		var row value.Map
		err := x.f.last.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
			row = value.Obj(value.Clone(value.Obj(control["tasks"])[root+"finalizers/0/work"]))
			return nil
		})
		if err != nil || row["state"] != "succeeded" {
			t.Fatalf("selected CI checkpoint unavailable: %v", err)
		}
		return row
	}
	initialCI := ciCheckpoint()
	readyReceipt := value.Obj(value.Obj(x.f.lastDevelop.Report["readiness"])["receipt"])
	if readyReceipt["head"] != head || !value.Text(readyReceipt["event"]) {
		t.Fatal("initial ready receipt did not establish a transition at the published head", readyReceipt)
	}

	for _, failure := range []struct {
		code int32
		want integrations.Status
	}{
		{http.StatusServiceUnavailable, integrations.Unavailable},
		{http.StatusNotFound, integrations.Unavailable},
		{http.StatusForbidden, integrations.Denied},
	} {
		failedRead.Store(failure.code)
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || status["state"] != "blocked" || !strings.Contains(value.String(status["error"]), string(failure.want)) ||
			x.f.lastDevelop.Report["ready"] == true || x.created["draft"] != false || draft.draft != 0 || !value.Equal(originalCalls, x.f.calls) {
			t.Fatalf("status %d must suspend readiness without a draft transition or repeated work: draft=%d, error=%v, result=%v", failure.code, draft.draft, err, status["error"])
		}
	}

	failedRead.Store(0)
	source.revision.Add(1)
	draft.lostDraft = true
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || status["state"] != "blocked" || x.f.lastDevelop.Report["ready"] == true ||
		x.created["draft"] != true || draft.ready != 1 || draft.draft != 1 || !value.Equal(originalCalls, x.f.calls) {
		t.Fatalf("confirmed drift must return the same head to draft before a fresh cycle: draft=%d, error=%v, result=%v", draft.draft, err, status["error"])
	}
	journal, err := publication.New(x.f.loc, x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := journal.Operations(x.f.last.PR)
	if err != nil {
		t.Fatal(err)
	}
	var correction value.Map
	for _, op := range ops {
		req := value.Obj(op["request"])
		if req["kind"] == publication.ConvertToDraft {
			if correction != nil || value.Obj(req["approved"])["prior_event"] != readyReceipt["event"] {
				t.Fatal("re-draft was duplicated or lost attribution to the original ready event")
			}
			correction = op
		}
	}
	if correction["status"] != "pending" {
		t.Fatal("lost re-draft response did not retain its original pending effect", correction)
	}

	draft.lostDraft = false
	status, err = x.f.run(&tasks.Continuation{})
	currentHead, headErr := gitstate.Resolve(ctx, x.remote, ref, "commit")
	corrected, readErr := journal.Load(value.String(correction["operation"]))
	currentReceipt := value.Obj(value.Obj(x.f.lastDevelop.Report["readiness"])["receipt"])
	if err != nil || headErr != nil || readErr != nil || status["state"] != "succeeded" || x.f.lastDevelop.Report["ready"] != true ||
		draft.ready != 2 || draft.draft != 1 || currentHead != head || currentReceipt["head"] != head || currentReceipt["event"] == readyReceipt["event"] ||
		corrected["status"] != "verified" || x.f.calls[root+"0"] != 2 || x.f.calls[root+"1"] != 1 {
		t.Fatalf("resume must reconcile once and refresh only the affected review at the same head: draft=%d, ready=%d, calls=%v, error=%v, head error=%v, journal error=%v, result=%v", draft.draft, draft.ready, x.f.calls, err, headErr, readErr, status["error"])
	}
	activeCI := ciCheckpoint()
	historical := false
	for _, entry := range value.List(activeCI["attempts"]) {
		attempt := value.Obj(entry)
		historical = historical || value.Equal(attempt["consumed"], initialCI["consumed"]) && value.Equal(attempt["result"], initialCI["result"])
	}
	if !historical || !value.Equal(initialCI["retries"], activeCI["retries"]) || value.Equal(initialCI["consumed"], activeCI["consumed"]) {
		t.Fatal("new CI observation must preserve the original checkpoint and retry usage")
	}
}
