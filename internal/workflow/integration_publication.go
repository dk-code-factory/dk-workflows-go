package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type integrationPublisher struct {
	runtime *Runtime
	request Request
	consume func(context.Context) error
}

func integrationExpected(pin github.LifecyclePin) value.Map {
	p := pin.Pull
	return value.Map{"head": p.Head, "base": p.Base, "target": p.BaseTip, "head_ref": p.HeadRef, "head_repository": p.HeadRepository, "base_ref": p.BaseRef, "draft": p.Draft}
}
func integrationOperation(operation value.Map) (value.Map, value.Map, error) {
	request := value.Obj(operation["request"])
	a, e := value.Obj(request["approved"]), value.Obj(request["expected"])
	if request["kind"] != "integration-push" || !value.Text(a["integration"]) || !value.Text(a["commit"]) || !value.Text(a["tree"]) || !value.Text(a["task"]) || len(e) != 7 {
		return nil, nil, errors.New("damaged integration publication")
	}
	return a, e, nil
}
func (p *integrationPublisher) authority(ctx context.Context, operation value.Map) error {
	r := p.runtime
	a, e, err := integrationOperation(operation)
	if err != nil {
		return err
	}
	if p.request.Inputs["analysis_only"] == true {
		return errors.New("analysis-only request cannot publish integration")
	}
	owner := ""
	var options value.Map
	if policy, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy); ok {
		owner, options = policy.Owner, policy.Options
	} else if p.request.Invocation.Skill == "dk-workflows:dk-pr-fix" || p.request.Invocation.Skill == "dk-workflows:dk-pr-review" {
		owner, options = p.request.Invocation.Skill, p.request.Invocation.Options
	}
	if owner == "" {
		return errors.New("integration publication requires original owning push permission")
	}

	if err = publication.ConfigAuthorization(r.Engine.Config, owner, r.Repository, r.Engine.Upstream, options)(ctx, "commit-suggestion", a); err != nil {
		return err
	}
	if r.Engine.Lifecycle != nil {
		if err = r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			if m["state"] == "canceled" {
				return errors.New("whole-workflow stop prevents integration publication")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	plan, err := r.Workspace.RetainedIntegration(value.String(a["integration"]))
	if err != nil {
		return err
	}
	if plan.Commit != a["commit"] || plan.Tree != a["tree"] {
		return errors.New("integration publication lost original commit/tree")
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || head != plan.Commit {
		return errors.Join(err, errors.New("local integration revision changed before publication"))
	}
	for _, parent := range []string{value.String(e["head"]), value.String(e["target"])} {
		if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", parent, head); err != nil {
			return errors.New("integration publication would lose foreign ancestry")
		}
	}
	if err = r.CheckWorkspace(ctx, "publication"); err != nil {
		return err
	}
	if p.consume != nil {
		return p.consume(ctx)
	}
	changes, err := gitstate.IntegrationCommitChanges(ctx, r.Directory, value.String(e["head"]), head)
	if err != nil {
		return err
	}
	effects := []policies.Change{}
	proposed := map[string]string{}
	for _, c := range changes {
		change, _ := integrationPolicyChange(c)
		effects = append(effects, change)
		if c.AfterHash != "" {
			bytes, e := r.Workspace.IntegrationContent(ctx, c.After)
			if e != nil {
				return e
			}
			proposed[c.Path] = string(bytes)
		}
	}
	candidate := p.request
	candidate.ID = value.String(a["task"])
	candidate.Inputs = value.Map{"external_integration_push": a, "expected": e}
	for _, key := range []string{"repository_decisions", "repository_setup", "decision_scope"} {
		if raw, ok := p.request.Inputs[key]; ok {
			candidate.Inputs[key] = raw
		}
	}
	candidate, err = r.attachDevelopment(ctx, candidate)
	if err != nil {
		return err
	}
	candidate = r.bindActionGate(candidate, ctx)
	p.consume, err = r.prepareIntegrationAction(ctx, candidate, policies.Action{Boundary: "push", Changes: effects, Evidence: value.MustDigest(value.Map{"expected": e, "approved": a})}, proposed)
	return err
}
func (p *integrationPublisher) Check(ctx context.Context, operation value.Map, after bool) error {
	r := p.runtime
	a, expected, err := integrationOperation(operation)
	if err != nil {
		return err
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	actual := integrationExpected(pin)
	wanted := value.Merge(expected, value.Map{})
	if after {
		wanted["head"] = a["commit"]
	}
	if !value.Equal(actual, wanted) {
		return errors.New("integration publication lifecycle changed; refresh actual head proof")
	}
	if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
		return err
	}
	return p.authority(ctx, operation)
}
func (p *integrationPublisher) Send(ctx context.Context, operation value.Map) (any, error) {
	a, expected, err := integrationOperation(operation)
	if err != nil {
		return nil, err
	}
	r := p.runtime
	// Check again immediately before Git negotiates the remote ref transaction.
	// The exact old-ref lease rejects deletion or movement during negotiation.
	// ControllerPush independently requires a descendant of that retained OID.
	// GitHub lifecycle/permission observations remain separate from Git's CAS;
	// they do not make cross-service changes or ABA transitions atomic.
	if err = p.Check(ctx, operation, false); err != nil {
		return nil, err
	}
	host := strings.Split(strings.TrimPrefix(r.Repository, "remote:"), "/")[0]
	remote := "https://" + host + "/" + value.String(expected["head_repository"]) + ".git"
	if _, err = github.RemoteIdentity(remote); err != nil {
		return nil, err
	}
	if r.integrationFault != nil {
		if err = r.integrationFault("before-push"); err != nil {
			return value.Map{"state": "not-started", "reason": err.Error()}, err
		}
	}
	receipt, err := tasks.ControllerPush(ctx, r.Directory, remote, value.String(a["commit"]), "refs/heads/"+value.String(expected["head_ref"]), value.String(expected["head"]))
	if r.integrationFault != nil {
		postErr := r.integrationFault("after-push")
		if postErr != nil && receipt != nil {
			receipt["post_send_error"] = postErr.Error()
		}
		err = errors.Join(err, postErr)
	}
	return receipt, err
}
func (p *integrationPublisher) Observe(ctx context.Context, operation value.Map) (any, error) {
	a, expected, err := integrationOperation(operation)
	if err != nil {
		return nil, err
	}
	pin, err := github.ObserveLifecycle(ctx, p.runtime.API, p.runtime.Repository, p.runtime.PR)
	if err != nil {
		return nil, err
	}
	if err := github.RequireWriteAccess(ctx, p.runtime.API, pin.Pull); err != nil {
		return nil, err
	}
	remote := "https://" + pin.Pull.Host + "/" + pin.Pull.HeadRepository + ".git"
	rejected := tasks.ControllerPushRejected(value.Obj(operation["response"]), p.runtime.Directory, remote, value.String(a["commit"]), "refs/heads/"+value.String(expected["head_ref"]), value.String(expected["head"]))
	if rejected {
		wanted := value.Merge(expected, value.Map{"head": pin.Pull.Head, "base": pin.Pull.Base, "target": pin.Pull.BaseTip})
		if !value.Equal(integrationExpected(pin), wanted) || pin.Pull.Head == expected["head"] {
			return nil, errors.New("conditional rejection requires current unchanged identity and a newly observed head")
		}
		plan, e := p.runtime.Workspace.RetainedIntegration(value.String(a["integration"]))
		if e != nil || plan.Commit != a["commit"] || plan.Tree != a["tree"] {
			return nil, errors.Join(e, errors.New("rejected publication lost original task/integration attribution"))
		}
	}
	if pin.Pull.Head != a["commit"] || rejected {
		ref := "refs/dk-workflows/integration-observation/" + value.Hash([]byte(p.runtime.PR)) + "/" + pin.Pull.Head
		remote := "https://" + pin.Pull.Host + "/" + pin.Pull.HeadRepository + ".git"
		if _, err = github.RemoteIdentity(remote); err != nil {
			return nil, err
		}
		if _, err = tasks.Git(ctx, p.runtime.Directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", remote, "refs/heads/"+pin.Pull.HeadRef+":"+ref); err != nil {
			return nil, err
		}
		actual, e := gitstate.Resolve(ctx, p.runtime.Directory, ref, "commit")
		if e != nil || actual != pin.Pull.Head {
			return nil, errors.New("remote changed during integration publication reconciliation")
		}
		fresh, e := github.ObserveLifecycle(ctx, p.runtime.API, p.runtime.Repository, p.runtime.PR)
		if e != nil {
			return nil, e
		}
		if e = pin.Check(fresh, true, true, true); e != nil {
			return nil, e
		}
		if rejected {
			return nil, &publication.NoEffectError{Evidence: value.Map{"disposition": "not_applied", "reason": "complete original native stale-lease rejection", "response": value.MustDigest(operation["response"]), "request_hash": operation["request_hash"], "task": a["task"], "remote_head": actual, "lifecycle": value.MustDigest(fresh)}}
		}
		if _, e = tasks.Git(ctx, p.runtime.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", value.String(a["commit"]), actual); e != nil {
			return nil, errors.New("integration push outcome uncertain; remote does not prove the original commit applied")
		}
	}
	return value.Map{"commit": a["commit"], "tree": a["tree"], "integration": a["integration"], "remote_head": pin.Pull.Head, "residual_race": "GitHub metadata and Git ref writes are separately observed"}, nil
}
func (r *Runtime) reconcileIntegrationPublications(ctx context.Context, request Request) error {
	// Integration-push operations belong to their canonical PR. Before initial
	// association there is no PR target to reconcile; empty enumerates all targets.
	if r.PR == "" {
		return nil
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return err
	}
	for _, operation := range operations {
		if value.Obj(operation["request"])["kind"] == "integration-push" && operation["status"] == "pending" {
			if _, err = journal.Execute(ctx, value.String(operation["operation"]), &integrationPublisher{runtime: r, request: request}, true); err != nil {
				return err
			}
		}
	}
	return nil
}
func (r *Runtime) publishIntegratedRevision(ctx context.Context, boundary string, request Request, pin github.LifecyclePin, id string) (github.LifecyclePin, error) {
	if boundary != "publication" && boundary != "ci" && boundary != "mark-ready" {
		return pin, nil
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil {
		return pin, err
	}
	if head == pin.Pull.Head {
		return pin, nil
	}
	// An interrupted CI repair owns its own push. Let its selected
	// finalizer observe the failed remote attempt before resuming it.
	if request.Invocation.Skill == "dk-workflows:dk-ci" && request.development != nil &&
		(boundary == "publication" && request.selectedFinalizer || boundary == "ci" && request.resumeCIRepair != "") {
		if ok, err := r.preparedCIRepairMatches(ctx, request, pin, head); err != nil || ok {
			return pin, err
		}
	}
	if id == "" {
		return pin, errors.New("unpublished local revision has no retained integration authority")
	}
	plan, err := r.Workspace.RetainedIntegration(id)
	if err != nil || plan.Commit != head {
		return pin, errors.Join(err, errors.New("unpublished revision differs from original integration"))
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return pin, err
	}
	approved := value.Map{"integration": id, "commit": plan.Commit, "tree": plan.Tree, "task": request.ID}
	operation, err := journal.Prepare(ctx, "integration-push", r.PR, integrationExpected(pin), approved)
	if err != nil {
		return pin, err
	}
	if _, err = journal.Execute(ctx, value.String(operation["operation"]), &integrationPublisher{runtime: r, request: request}, false); err != nil {
		return pin, fmt.Errorf("integration publication requires reconciliation: %w", err)
	}
	return github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
}
