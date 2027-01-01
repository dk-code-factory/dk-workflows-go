package publication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ForkCI uses the existing send-once journal. Ready must validate current clean
// incoming-review evidence and owning permission; serialized booleans cannot
// grant this capability. Reconciliation itself observes the original run only.
type ForkCI struct {
	Review        string
	API           github.API
	Ready         func(context.Context) error
	ReconcileOnly bool
	Wait          time.Duration
}

func forkRequest(operation value.Map) (github.Pull, value.Map, error) {
	var p github.Pull
	r := value.Obj(operation["request"])
	a := value.Obj(r["approved"])
	b, err := json.Marshal(a["pull"])
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil || r["kind"] != "ci-approve" || r["target"] != p.URL || !sha.MatchString(p.Head) || !sha.MatchString(p.BaseTip) || !positive(a["run_id"]) || !positive(a["attempt"]) || !positive(a["repository_id"]) || !positive(a["head_repository_id"]) {
		return p, nil, errors.New("invalid retained fork approval identity")
	}
	return p, a, nil
}

func (f ForkCI) Check(ctx context.Context, operation value.Map, after bool) error {
	p, a, err := forkRequest(operation)
	if err != nil {
		return err
	}
	if f.ReconcileOnly {
		if after {
			return nil
		}
		return errors.New("read-only reconciliation cannot dispatch approval")
	}
	if !after && (f.Review == "" || value.Obj(value.Obj(operation["request"])["expected"])["review"] != f.Review) {
		return errors.New("fork approval review was refreshed")
	}
	if f.Ready == nil || f.API == nil {
		return errors.New("current incoming-review evidence required")
	}
	if err = f.Ready(ctx); err != nil {
		return err
	}
	pin, err := github.ObserveLifecycle(ctx, f.API, p.Host+"/"+p.Repository, p.URL)
	if err != nil {
		return err
	}
	// Pull's private lifecycle completeness is deliberately not serialized.
	if !value.Equal(pin.Pull.HeadRepositoryID, a["head_repository_id"]) || !value.Equal(pin.Pull.BaseRepositoryID, a["repository_id"]) || pin.Pull.Head != p.Head || pin.Pull.Base != p.Base || pin.Pull.BaseTip != p.BaseTip || pin.Pull.HeadRepository != p.HeadRepository || pin.Pull.HeadRef != p.HeadRef || pin.Pull.BaseRef != p.BaseRef || pin.Pull.Draft || pin.Pull.AuthorID != p.AuthorID {
		return errors.New("reviewed PR changed before fork CI approval")
	}
	run, err := github.ForkRun(ctx, f.API, p, value.Int(a["run_id"]), value.Int(a["attempt"]))
	if err != nil {
		return err
	}
	if !value.Equal(run["repository_id"], a["repository_id"]) || !value.Equal(run["head_repository_id"], a["head_repository_id"]) {
		return errors.New("fork run repository identity changed")
	}
	if !after && (run["status"] != "action_required" && run["conclusion"] != "action_required" || value.Int(run["jobs"]) != 0) {
		return errors.New("run no longer has a fork execution gate")
	}
	current, err := github.ObserveLifecycle(ctx, f.API, p.Host+"/"+p.Repository, p.URL)
	if err != nil {
		return err
	}
	if current.Pull.AuthorID != p.AuthorID {
		return errors.New("reviewed author changed during fork gate inspection")
	}
	return pin.Check(current, true, true, true)
}

func (f ForkCI) Send(ctx context.Context, operation value.Map) (any, error) {
	if f.ReconcileOnly {
		return nil, errors.New("read-only reconciliation cannot dispatch approval")
	}
	p, a, err := forkRequest(operation)
	if err != nil {
		return nil, err
	}
	return f.API.Call(ctx, "POST", fmt.Sprintf("repos/%s/actions/runs/%d/approve", p.Repository, value.Int(a["run_id"])), nil)
}

func (f ForkCI) Observe(ctx context.Context, operation value.Map) (any, error) {
	p, a, err := forkRequest(operation)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(f.Wait)
	for {
		run, err := github.ForkExecution(ctx, f.API, p, value.Int(a["run_id"]), value.Int(a["attempt"]))
		if err != nil {
			return nil, err
		}
		if !value.Equal(run["repository_id"], a["repository_id"]) || !value.Equal(run["head_repository_id"], a["head_repository_id"]) {
			return nil, errors.New("fork execution repository identity changed")
		}
		status := run["status"]
		if (status == "queued" || status == "in_progress" || status == "completed") && value.Int(run["jobs"]) > 0 && run["conclusion"] != "action_required" {
			break
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, errors.New("fork execution transition unobserved; reconcile without resend")
		}
		if remaining > 500*time.Millisecond {
			remaining = 500 * time.Millisecond
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return value.Map{"run_id": a["run_id"], "attempt": a["attempt"], "execution_observed": true, "ci_success": nil}, nil
}

// The target preparation and dispatch locks are held by Journal.Prepare.
// Only the review proof may change for this exact unsent fork gate.
func refreshForkApproval(op, request value.Map) (value.Map, error) {
	previous := value.Obj(op["request"])
	if op["status"] != "prepared" || op["intent"] != nil || op["response"] != nil || op["receipt"] != nil || !value.Equal(previous["approved"], request["approved"]) {
		return nil, errors.New("fork approval identity or dispatch state changed")
	}
	expected := value.Obj(request["expected"])
	if len(expected) != 1 || !value.Text(expected["review"]) {
		return nil, errors.New("current fork review reference required")
	}
	if value.Obj(previous["expected"])["review"] == expected["review"] {
		return op, nil
	}
	path := value.String(op["operation"])
	next := value.Clone(op).(value.Map)
	delete(next, "operation")
	next["preparations"] = append(value.List(next["preparations"]), previous)
	refreshed := value.Merge(request, value.Map{"expected": value.Map{"previous_preparation": op["request_hash"]}})
	next["request"], next["request_hash"] = refreshed, value.MustDigest(refreshed)
	if err := storage.Write(path, next); err != nil {
		return nil, err
	}
	next["operation"] = path
	return next, nil
}

func checkForkPreparations(op, request value.Map) error {
	history := value.List(op["preparations"])
	if op["preparations"] != nil && len(history) == 0 {
		return errors.New("invalid fork approval history")
	}
	var previous any
	for _, raw := range history {
		prior := value.Obj(raw)
		expected := value.Obj(prior["expected"])
		if prior["kind"] != request["kind"] || prior["target"] != request["target"] || !value.Equal(prior["approved"], request["approved"]) || !value.Text(expected["review"]) || expected["previous_preparation"] != previous {
			return errors.New("fork approval preparation history changed")
		}
		previous = value.MustDigest(prior)
	}
	if value.Obj(request["expected"])["previous_preparation"] != previous {
		return errors.New("missing or changed fork approval history")
	}
	return nil
}
