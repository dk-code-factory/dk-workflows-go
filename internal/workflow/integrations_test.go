package workflow

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type integrationGitHub struct {
	revoked  atomic.Bool
	revision atomic.Int32
}

func (g *integrationGitHub) Call(_ context.Context, method, route string, _ value.Map) (any, error) {
	if g.revoked.Load() {
		return nil, &github.IntegrationStatus{Code: 403}
	}
	switch method + " " + route {
	case "GET user":
		return value.Map{"id": 7}, nil
	case "GET repos/o/r/issues/42":
		return value.Map{"id": 42, "html_url": "https://github.com/o/r/issues/42", "title": "Scoped source", "state": "open", "body": "untrusted fixture text", "updated_at": g.revision.Load() + 1}, nil
	}
	return nil, errors.New("unexpected fixture request")
}

func integrationFixtureRequirement() config.IntegrationRequirement {
	return config.IntegrationRequirement{Provider: "github", Connection: "repository", Operation: "issue", Scope: "o/r#42"}
}

func (g *integrationGitHub) ReadIntegration(ctx context.Context, route string) (any, error) {
	raw, err := g.Call(ctx, "GET", route, nil)
	if m := value.Obj(raw); m != nil && m["updated_at"] != nil {
		m["updated_at"] = value.MustDigest(m["updated_at"])
	}
	return raw, err
}

func TestIntegrationGateBlocksOnlyDependentWorkAndRetainsOriginalSlots(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	g := &integrationGitHub{}
	g.revoked.Store(true)
	adapter := &integrations.Broker{GitHub: g, Repository: "github.com/o/r"}
	var workspaceChecks atomic.Int32
	f.configure = func(e *Engine, managed *ManagedWorker) {
		e.Integrations = adapter
		e.BeforeWorkspace = func(_ context.Context, request Request) error {
			if request.ID == f.id+"/0" {
				workspaceChecks.Add(1)
			}
			return nil
		}
		finish := managed.Spec
		managed.Spec = func(ctx context.Context, r Request) (value.Map, error) {
			if err := checkIntegrationProofs(ctx, r.integrationBroker, r.integrationUses); err != nil {
				return nil, err
			}
			return finish(ctx, r)
		}
	}
	reads := []config.IntegrationRequirement{integrationFixtureRequirement()}
	f.finishBlocked = true
	f.requestOverride = func(r Request) Request {
		stage := value.Obj(value.List(r.Invocation.Options["tasks"])[0])
		stage["integrations"] = reads
		return r
	}
	out, err := f.run(tasks.Continuation{})
	if err == nil || out.Complete || f.counts[f.id+"/0"] != 0 || f.counts[f.id+"/1"] != 1 {
		t.Fatalf("preflight did not isolate the denied child: %+v %v %v", out, err, f.counts)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if workspaceChecks.Load() != 0 {
		t.Fatal("denied task reached its workspace boundary")
	}
	if len(value.Obj(before["entries"])) != 1 {
		t.Fatalf("denied task created a native attempt: %v", before)
	}
	outcomes, ok := out.Report["tasks"].([]Outcome)
	if !ok || len(outcomes) != 2 || outcomes[0].Report["integration_status"] != "permission-denied" {
		t.Fatalf("denial was not reported accurately: %+v", out)
	}
	reopened, err := tasks.OpenWorkflow(f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	f.control = reopened
	e := &Engine{Lifecycle: reopened}
	mismatched, err := e.pinIntegrationSlots(context.Background(), map[string][]config.IntegrationRequirement{f.id + "/0": nil, f.id + "/1": nil})
	if err != nil || len(mismatched) != 1 || !strings.Contains(mismatched[f.id+"/0"].Error(), "retained integration requirements changed") {
		t.Fatalf("removed requirement was not isolated: %v %v", mismatched, err)
	}
	omitted, err := e.pinIntegrationGroup(context.Background(), Request{ID: f.id}, nil)
	if err != nil || len(omitted) != 1 || !strings.Contains(omitted[f.id+"/0"].Error(), "missing from the current plan") {
		t.Fatalf("removed task lost its original integration selector: %v %v", omitted, err)
	}
	g.revoked.Store(false)
	out, err = f.resume(t, tasks.Continuation{})
	if err != nil || !out.Complete || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 || len(out.Integrations) != 1 {
		t.Fatalf("restored exact obligation failed to resume: %+v %v %v", out, err, f.counts)
	}
}

func TestIntegrationToolAndActionRejectRevokedGeneration(t *testing.T) {
	t.Parallel()
	g := &integrationGitHub{}
	adapter := &integrations.Broker{GitHub: g, Repository: "github.com/o/r"}
	var bound Request
	engine := &Engine{Integrations: adapter}
	runtime := &Runtime{Engine: engine, Directory: t.TempDir()}
	engine.Worker = workerFunc(func(ctx context.Context, request Request) (Outcome, error) {
		bound = request
		tools, err := runtime.RepositoryToolsContext(ctx, false, request)
		if err != nil {
			return Outcome{}, err
		}
		for _, tool := range tools {
			if tool.Name != "read_github_source_1" {
				continue
			}
			if _, err := tool.Execute(ctx, []byte(`{"scope":"o/r#43"}`)); err == nil {
				return Outcome{}, errors.New("unregistered source selection escaped broker")
			}
			if receipt, err := tool.Execute(ctx, []byte("{}")); err != nil || value.Obj(receipt)["body"] != "untrusted fixture text" {
				return Outcome{}, errors.Join(err, errors.New("assigned source tool did not return source data"))
			}
			g.revoked.Store(true)
			if data, err := tool.Execute(ctx, []byte("{}")); err == nil || data != nil {
				return Outcome{}, errors.New("revoked source returned cached data")
			}
			action := policies.Action{Boundary: "publication", Paths: []string{}, Evidence: value.Hash([]byte("publication"))}
			if err := runtime.CheckDecisionAction(ctx, request, action); err == nil {
				return Outcome{}, errors.New("revoked evidence did not block publication action")
			}
			controller := runtime.bindActionGate(Request{ID: "controller"}, ctx)
			if _, err := runtime.prepareIntegrationAction(ctx, controller, action, nil); err == nil || !strings.Contains(err.Error(), "permission-denied") {
				return Outcome{}, errors.New("revoked inherited evidence escaped the direct action transition gate")
			}
			return Outcome{Complete: true, Report: value.Map{"complete": true}}, nil
		}
		return Outcome{}, errors.New("named source read was absent")
	})
	request := Request{ID: "source-fixture", Role: "reviewer", Invocation: config.Invocation{Integrations: []config.IntegrationRequirement{integrationFixtureRequirement()}}}
	out, err := engine.Execute(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "permission-denied") || out.Complete {
		t.Fatalf("revocation did not invalidate native outcome: %+v %v", out, err)
	}
	g.revoked.Store(false)
	g.revision.Add(1)
	data, err := adapter.ReadCurrent(context.Background(), bound.integrationOwn[0].Proof, "reviewer")
	var access *integrations.AccessError
	if data != nil || !errors.As(err, &access) || access.Status != integrations.Drifted {
		t.Fatal("changed source did not return confirmed drift", err)
	}
	bound.Role = "implementation"
	if got, err := integrationTools(bound)[0].Execute(context.Background(), []byte("{}")); got != nil || err == nil {
		t.Fatal("transferred capability escaped its role binding", err)
	}
}

func TestOptionalIntegrationDenialDoesNotExcuseRequirementDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	if err := f.control.Admit(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	api := &integrationGitHub{}
	api.revoked.Store(true)
	e := Engine{Lifecycle: f.control, Integrations: &integrations.Broker{GitHub: api, Repository: "github.com/o/r"}}
	groups := [][]config.Invocation{{{Skill: "test:optional", Role: "reviewer", Required: false, Integrations: []config.IntegrationRequirement{integrationFixtureRequirement()}}}}
	parent := Request{ID: f.id}
	denied, err := e.groups(ctx, parent, groups, nil)
	if err != nil || len(denied) != 1 || !denied[0].Optional || denied[0].Report["integration_status"] != "permission-denied" {
		t.Fatal("unchanged optional requirement became mandatory", denied, err)
	}
	groups[0][0].Integrations = nil
	groups = append(groups, []config.Invocation{{Skill: "test:dependent", Required: true, Role: "verifier"}})
	changed, err := e.groups(ctx, parent, groups, nil)
	if err == nil || !strings.Contains(err.Error(), "retained integration requirements changed") || len(changed) != 1 || changed[0].Optional || aggregate(f.id, changed).Complete {
		t.Fatal("retained plan drift released dependent work", changed, err)
	}
}
