package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type ciRepairPublisher struct {
	runtime *Runtime
	request Request
}

func (p *ciRepairPublisher) Check(ctx context.Context, operation value.Map, after bool) error {
	ctx = context.WithValue(ctx, ciRepairReconciliationKey{}, true)
	r := p.runtime
	if err := checkDevelopmentStop(ctx, p.request); err != nil {
		return err
	}
	req := value.Obj(operation["request"])
	a, e := value.Obj(req["approved"]), value.Obj(req["expected"])
	if req["target"] != r.PR || (req["kind"] != "ci-repair-push" && req["kind"] != "fix-repair-push" && req["kind"] != "ci-rerun") || !value.Text(a["task"]) || !value.Text(e["head"]) {
		return errors.New("invalid CI operation identity")
	}
	owner, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy)
	if !ok || owner.Owner != "dk-workflows:dk-pr-fix" {
		return errors.New("CI effects require owning fix authority")
	}
	if err := publication.ConfigAuthorization(r.Engine.Config, owner.Owner, r.Repository, r.Engine.Upstream, owner.Options)(ctx, "commit-suggestion", a); err != nil {
		return err
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	expected := e
	if after && (req["kind"] == "ci-repair-push" || req["kind"] == "fix-repair-push") {
		expected = value.Merge(e, value.Map{"head": pin.Pull.Head, "base": pin.Pull.Base, "target": pin.Pull.BaseTip})
	}
	if !value.Equal(integrationExpected(pin), expected) {
		return errors.New("CI operation lifecycle changed; reconcile private operation")
	}
	if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
		return err
	}
	if err = r.Workspace.Check(ctx, "publication"); err != nil {
		return err
	}
	if !after {
		if err = r.inspectCIRound(ctx, p.request); err != nil {
			return err
		}
	}
	if req["kind"] == "ci-rerun" {
		if !after {
			timeout := time.Minute
			if a["flake_rerun_proof"] != nil {
				timeout = 45 * time.Second
			}
			_, err := ci.Classify(ctx, timeout, nil, func(call context.Context) (bool, error) {
				reader := r.evidenceReader()
				if err := reader.checkRerunEvidence(call, pin, a); err != nil {
					return false, err
				}
				return true, requireCIRerunAttempt(call, reader.API, pin.Pull, a, false)
			})
			if err != nil {
				return err
			}
		} else if err := requireCIRerunAttempt(ctx, r.API, pin.Pull, a, true); err != nil {
			return err
		}
		candidate := p.request
		candidate.ID = value.String(a["task"])
		candidate.Inputs = value.Merge(candidate.Inputs, value.Map{"ci_operation": req})
		candidate, err = r.attachDevelopment(ctx, candidate)
		if err != nil {
			return err
		}
		candidate = r.bindActionGate(candidate, ctx)
		action := policies.Action{Boundary: "publication", Changes: []policies.Change{}, Evidence: value.MustDigest(req)}
		consume, err := r.prepareIntegrationAction(ctx, candidate, action, map[string]string{})
		if err != nil {
			return err
		}
		return consume(ctx)
	}
	plan, state, err := r.Workspace.RetainedCommits(value.String(a["plan"]))
	if err != nil || state != "applied" || plan.ID != a["plan"] || plan.After.Head != a["commit"] {
		return errors.Join(err, errors.New("CI repair lost original prepared commit"))
	}
	if err = r.verifyCommitAssessment(ctx, plan); err != nil {
		return err
	}
	if !after && req["kind"] == "fix-repair-push" {
		local := p.request
		local.ID = value.String(a["task"])
		ciMode, modeErr := r.developmentCIRound(ctx, local)
		if modeErr != nil {
			return modeErr
		}
		if !ciMode {
			if err = r.requireLocalFixPublication(ctx, local, plan.After.Head, value.Obj(a["local_validation"])); err != nil {
				return err
			}
		}
	}
	scope := gitstate.CommitScope{Task: plan.Task, Base: plan.Base, Governing: plan.Governing, Rules: plan.Rules}
	request := p.request
	request.ID = value.String(a["task"])
	candidate, action, err := r.commitAction(ctx, request, scope, plan, "push")
	if err != nil {
		return err
	}
	proposed := map[string]string{}
	for _, c := range action.Changes {
		if c.After != "" {
			b, _, err := storageReadRepair(r.Directory, c.Path)
			if err != nil {
				return err
			}
			proposed[c.Path] = string(b)
		}
	}
	consume, err := r.prepareIntegrationAction(ctx, candidate, action, proposed)
	if err != nil {
		return err
	}
	if err = consume(ctx); err != nil {
		return err
	}
	if after {
		_, err = p.observeRepairPush(ctx, operation)
	}
	return err
}
func requireCIRerunAttempt(ctx context.Context, api github.API, pull github.Pull, approved value.Map, after bool) error {
	run, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/actions/runs/%d", pull.Repository, value.Int(approved["run_id"])), nil)
	m := value.Obj(run)
	attempt := value.Int(approved["attempt"])
	if after {
		attempt++
	}
	if err != nil || m["head_sha"] != pull.Head || !value.Equal(m["id"], approved["run_id"]) ||
		value.Int(m["run_attempt"]) != attempt || !after && m["status"] != "completed" {
		return errors.Join(err, errors.New("CI rerun requires exact current run/attempt"))
	}
	return nil
}

func (p *ciRepairPublisher) Send(ctx context.Context, operation value.Map) (any, error) {
	req := value.Obj(operation["request"])
	if err := p.Check(ctx, operation, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	r := p.runtime
	a, e := value.Obj(req["approved"]), value.Obj(req["expected"])
	if req["kind"] == "ci-rerun" {
		pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
		if err != nil || !value.Equal(integrationExpected(pin), e) {
			return nil, publication.BeforeDispatch(errors.Join(err, errors.New("CI rerun lifecycle changed before send")))
		}
		if err := requireCIRerunAttempt(ctx, r.API, pin.Pull, a, false); err != nil {
			return nil, publication.BeforeDispatch(err)
		}
		return r.API.Call(ctx, "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", pin.Pull.Repository, value.Int(a["run_id"])), nil)
	}
	host := strings.Split(strings.TrimPrefix(r.Repository, "remote:"), "/")[0]
	remote := "https://" + host + "/" + value.String(e["head_repository"]) + ".git"
	if _, err := github.RemoteIdentity(remote); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	if r.integrationFault != nil {
		if err := r.integrationFault("before-ci-repair-push"); err != nil {
			return nil, publication.BeforeDispatch(err)
		}
	}
	return tasks.ControllerPush(ctx, r.Directory, remote, value.String(a["commit"]), "refs/heads/"+value.String(e["head_ref"]), value.String(e["head"]))
}
func (p *ciRepairPublisher) Observe(ctx context.Context, operation value.Map) (any, error) {
	// A pending send is read-only. No ambiguous outcome grants another send.
	if err := p.Check(ctx, operation, true); err != nil {
		return nil, err
	}
	a := value.Obj(value.Obj(operation["request"])["approved"])
	if value.Obj(operation["request"])["kind"] == "ci-rerun" {
		return value.Map{"head": value.Obj(value.Obj(operation["request"])["expected"])["head"], "run_id": a["run_id"], "attempt": value.Int(a["attempt"]) + 1}, nil
	}
	return p.observeRepairPush(ctx, operation)
}

// Observe a retained push through native rejection or reachable commit ancestry.
// Compatible later heads establish the original effect without granting a resend.
func (p *ciRepairPublisher) observeRepairPush(ctx context.Context, operation value.Map) (value.Map, error) {
	r := p.runtime
	req := value.Obj(operation["request"])
	a, expected := value.Obj(req["approved"]), value.Obj(req["expected"])
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	wanted := value.Merge(expected, value.Map{"head": pin.Pull.Head, "base": pin.Pull.Base, "target": pin.Pull.BaseTip})
	if !value.Equal(integrationExpected(pin), wanted) {
		return nil, errors.New("repair push identity changed during reconciliation")
	}
	if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
		return nil, err
	}
	remote := "https://" + pin.Pull.Host + "/" + pin.Pull.HeadRepository + ".git"
	if _, err = github.RemoteIdentity(remote); err != nil {
		return nil, err
	}
	rejected := tasks.ControllerPushRejected(value.Obj(operation["response"]), r.Directory, remote, value.String(a["commit"]), "refs/heads/"+value.String(expected["head_ref"]), value.String(expected["head"]))
	if pin.Pull.Head != a["commit"] || rejected {
		ref := "refs/dk-workflows/ci-repair-observation/" + value.Hash([]byte(r.PR)) + "/" + pin.Pull.Head
		if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", remote, "refs/heads/"+pin.Pull.HeadRef+":"+ref); err != nil {
			return nil, err
		}
		actual, err := gitstate.Resolve(ctx, r.Directory, ref, "commit")
		if err != nil || actual != pin.Pull.Head {
			return nil, errors.Join(err, errors.New("remote moved during repair push observation"))
		}
		fresh, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
		if err != nil {
			return nil, err
		}
		if err = pin.Check(fresh, true, true, true); err != nil {
			return nil, err
		}
		if rejected {
			return nil, &publication.NoEffectError{Evidence: value.Map{"disposition": "not_applied", "reason": "complete original native stale-lease rejection", "response": value.MustDigest(operation["response"]), "request_hash": operation["request_hash"], "task": a["task"], "remote_head": actual, "lifecycle": value.MustDigest(fresh)}}
		}
		if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", value.String(a["commit"]), actual); err != nil {
			return nil, errors.New("repair push remains uncertain; remote does not contain original commit")
		}
	}
	return value.Map{"head": a["commit"], "plan": a["plan"], "remote_head": pin.Pull.Head, "residual_race": "GitHub lifecycle reads and Git ref CAS are separate"}, nil
}

func (r *Runtime) publishCIRepair(ctx context.Context, request Request, pin github.LifecyclePin, plan gitstate.CommitPlan, record value.Map) error {
	return r.publishRepair(ctx, request, pin, plan, record, "ci-repair-push", updateCIRepair)
}

// A verified pre-dispatch stop retains the original intent but proves
// that retrying with a fresh preparation cannot duplicate a remote push.
func unsentRepair(op value.Map) bool {
	return op["status"] == "prepared" || op["status"] == "not_applied" && op["pre_dispatch_stop"] != nil
}

func (r *Runtime) publishRepair(ctx context.Context, request Request, pin github.LifecyclePin, plan gitstate.CommitPlan, record value.Map, kind string, update func(context.Context, Request, value.Map, value.Map) error) error {
	journal, err := r.publicationJournal()
	if err != nil {
		return err
	}
	var operation value.Map
	if path := value.String(record["operation"]); path != "" {
		operation, err = journal.Load(path)
		if err != nil {
			return err
		}
		req := value.Obj(operation["request"])
		approved := value.Obj(req["approved"])
		if request.resumeCIRepair != "" && !unsentRepair(operation) ||
			req["kind"] != kind || req["target"] != r.PR || approved["task"] != record["task"] ||
			approved["plan"] != plan.ID || approved["commit"] != plan.After.Head {
			return errors.New("prepared repair no longer matches the original commit plan")
		}
		operation["operation"] = path
		if operation["pre_dispatch_stop"] != nil {
			if !value.Equal(req["expected"], integrationExpected(pin)) {
				return errors.New("unsent repair lifecycle changed before retry")
			}
			operation = nil
		}
	}
	if operation == nil {
		approved := value.Map{"task": record["task"], "plan": plan.ID, "commit": plan.After.Head}
		if proof := record["local_validation"]; proof != nil {
			approved["local_validation"] = proof
		}
		operation, err = journal.Prepare(ctx, kind, r.PR, integrationExpected(pin), approved)
	}
	if err != nil {
		return err
	}
	path := value.String(operation["operation"])
	if err = update(ctx, request, record, value.Map{"phase": "publishing", "operation": path}); err != nil {
		return err
	}
	if r.integrationFault != nil {
		if err = r.integrationFault("after-" + strings.TrimSuffix(kind, "-push") + "-preparation"); err != nil {
			return err
		}
	}
	_, err = journal.Execute(ctx, path, &ciRepairPublisher{r, request}, false)
	return err
}

// Reassess every failure after each verified successor. Prefer the least
// attempted workflow so one persistently failing run cannot monopolize retries.
func nextCIRerun(snapshot value.Map) (int, int, error) {
	runs := map[int]int{}
	var run, attempt int
	for _, raw := range value.List(snapshot["checks"]) {
		c := value.Obj(raw)
		if c["bucket"] != "fail" {
			continue
		}
		id, n := value.Int(c["run_id"]), value.Int(c["attempt"])
		if id < 1 || n < 1 || !value.Equal(c["run_id"], id) || !value.Equal(c["attempt"], n) || runs[id] != 0 && runs[id] != n {
			return 0, 0, errors.New("invalid or conflicting failed workflow attempt")
		}
		runs[id] = n
		if run == 0 || n < attempt || n == attempt && id < run {
			run, attempt = id, n
		}
	}
	if run == 0 {
		return 0, 0, errors.New("no exact run available for rerun")
	}
	return run, attempt, nil
}

func (r *Runtime) rerunCI(ctx context.Context, request Request, pin github.LifecyclePin, snapshot, record value.Map) error {
	run, attempt, err := nextCIRerun(snapshot)
	if err != nil {
		return err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return err
	}
	if err = reserveCIAction(ctx, request, record, "rerun"); err != nil {
		return err
	}

	var operation value.Map
	approved := value.Map{"task": record["task"], "head": pin.Pull.Head, "run_id": run, "attempt": attempt}
	if snapshot["flake_rerun_proof"] != nil {
		approved["flake_rerun_proof"] = snapshot["flake_rerun_proof"]
	} else {
		approved["infrastructure"] = record["infrastructure"]
	}
	if path := value.String(record["operation"]); path != "" {
		operation, err = journal.Load(path)
		if err != nil {
			return err
		}
		operation["operation"] = path
		if status := operation["status"]; status == "not_applied" || status == "prepared" &&
			!value.Equal(value.Obj(operation["request"])["approved"], approved) {
			operation = nil // A prior intent is proved unsent. Prepare current evidence.
		}
	}
	if operation == nil {
		operation, err = journal.Prepare(ctx, "ci-rerun", r.PR, integrationExpected(pin), approved)
	}
	if err != nil {
		return err
	}
	path := value.String(operation["operation"])
	if err = updateCIRepair(ctx, request, record, value.Map{"phase": "rerunning", "operation": path}); err != nil {
		return err
	}
	_, err = journal.Execute(ctx, path, &ciRepairPublisher{r, request}, false)
	return err
}

type ciRepairReconciliationKey struct{}

func (r *Runtime) reconcileCIRepairs(ctx context.Context, request Request) error {
	if r.PR == "" || ctx.Value(ciRepairReconciliationKey{}) == true {
		return nil
	}
	ctx = context.WithValue(ctx, ciRepairReconciliationKey{}, true)
	journal, err := r.publicationJournal()
	if err != nil {
		return err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return err
	}
	for _, operation := range operations {
		kind := value.Obj(operation["request"])["kind"]
		if (kind == "ci-repair-push" || kind == "fix-repair-push" || kind == "ci-rerun") && operation["status"] == "pending" {
			request, err = r.attachDevelopment(ctx, request)
			if err != nil {
				return err
			}
			if request.development == nil {
				return errors.New("pending CI effect requires original development authority")
			}
			if _, err = journal.Execute(ctx, value.String(operation["operation"]), &ciRepairPublisher{r, request}, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Router envelopes must reach their owning fix policy before pending effects
// reconcile. They perform no integration edits or native work while deferred.
func (r *Runtime) deferCIRepairRouting(ctx context.Context, request Request) (bool, error) {
	if ctx.Value(suggestionPolicyKey{}) != nil || r.PR == "" {
		return false, nil
	}
	switch request.Invocation.Skill {
	case config.DevelopSkill, "dk-workflows:dk-pr-iter", "dk-workflows:dk-pr-fix":
	default:
		return false, nil
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return false, err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return false, err
	}
	for _, operation := range operations {
		kind := value.Obj(operation["request"])["kind"]
		if operation["status"] == "pending" && (kind == "ci-repair-push" || kind == "fix-repair-push" || kind == "ci-rerun") {
			return true, nil
		}
	}
	return false, nil
}

func (r *Runtime) checkRerunEvidence(call context.Context, pin github.LifecyclePin, a value.Map) error {
	snapshot, err := github.RoundSnapshot(call, r.API, pin.Pull)
	if err != nil {
		return err
	}
	if a["flake_rerun_proof"] != nil {
		verified, err := r.verifyRoundFlakes(call, pin.Pull, snapshot)
		if err != nil || verified["result"] != "known_flakes" || !value.Equal(verified["flake_rerun_proof"], a["flake_rerun_proof"]) {
			return errors.Join(err, errors.New("flake rerun evidence changed or is unavailable"))
		}
		fresh, err := github.RoundSnapshot(call, r.API, pin.Pull)
		if err != nil || !sameFlakeRound(snapshot, fresh) {
			return errors.Join(err, errors.New("flake rerun attempt changed while checking proof"))
		}
	} else {
		proof := value.Obj(a["infrastructure"])
		evidence, err := r.diagnosisEvidence(call, pin.Pull, snapshot, value.Bool(proof["tails"]))
		if err != nil || !value.Text(proof["diagnosis"]) || evidence["changes"] == nil || proof["capture"] != value.MustDigest(evidence) {
			return errors.Join(err, errors.New("infrastructure rerun evidence changed or unavailable"))
		}
	}
	return nil
}
