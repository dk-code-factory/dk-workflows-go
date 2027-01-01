package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Prior outcomes are already retained by the owning live finalizer. Never
// introduce a second completion marker or persist the candidate patch.
func (r *Runtime) priorProse(ctx context.Context, id string) (value.Map, error) {
	control := r.Engine.Lifecycle
	if control == nil {
		return nil, nil
	}
	var attempts []any
	if err := control.InspectPolicies(ctx, func(m value.Map) error {
		attempts = value.List(value.Obj(value.Obj(m["tasks"])[id])["attempts"])
		return nil
	}); err != nil {
		return nil, err
	}
	for n := len(attempts) - 1; n >= 0; n-- {
		row := value.Obj(attempts[n])
		if row["state"] != "succeeded" {
			continue
		}
		raw, err := control.Outcome(row)
		if err != nil {
			return nil, err
		}
		var out Outcome
		if err := decodeOutcome(raw, &out); err != nil || out.ID != id || !outcomeSatisfied(out) {
			return nil, errors.Join(err, errors.New("damaged prose checkpoint"))
		}
		if out.Report["pending_prose_commit"] != nil {
			continue
		}
		return out.Report, nil
	}
	return nil, nil
}

func (r *Runtime) proseContext(ctx context.Context, child Request, p github.Pull) (string, error) {
	fresh, err := r.RefreshSetupContext(ctx, child)
	if err != nil {
		return "", err
	}
	role, err := r.Engine.Config.Behavior(child.Invocation.Skill, "", r.Repository, r.Engine.Upstream, child.Invocation.Behavior, child.Invocation.Options)
	if err != nil {
		return "", err
	}
	inputs := value.Merge(fresh.Inputs, value.Map{})
	for _, field := range []string{"head", "base", "target", "prose_candidate"} {
		delete(inputs, field)
	}
	return value.MustDigest(value.Map{"pr": p.URL, "base": p.Base, "target": p.BaseTip, "invocation": child.Invocation, "role": role.Fingerprint, "execution": r.Engine.ExecutionIdentity, "scope": child.Binding, "inputs": inputs}), nil
}

func (r *Runtime) proseBaseline(ctx context.Context, id, governing string, p github.Pull, prior value.Map) (string, string, error) {
	c := value.Obj(prior["prose_candidate"])
	if c == nil || c["governing"] != governing {
		return p.Base, "", nil
	}
	refs := value.Obj(prior["prose_cleanup"])
	proof := value.Obj(value.Obj(prior["finalizer_completion"])["proof"])
	output := value.String(refs["output"])
	if !publicationSHA.MatchString(output) || c["pr"] != p.URL || c["target"] != p.BaseTip || c["base"] != p.Base || refs["head"] != c["head"] || refs["baseline"] != c["baseline"] {
		return "", "", errors.New("damaged previous prose references")
	}
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok || worker.Store == nil {
		return "", "", errors.New("original prose assignments unavailable")
	}
	producer := value.String(value.Obj(proof["producer"])["task"])
	if producer != id+"/work" && !strings.HasPrefix(producer, id+"/work/") {
		return "", "", errors.New("foreign prose assignment")
	}
	var reports []value.Map
	for _, field := range []string{"producer", "verification"} {
		ref := value.Obj(proof[field])
		task := value.String(ref["task"])
		if field == "verification" && task != producer+"/finalizer-verification" {
			return "", "", errors.New("foreign prose verification")
		}
		native := value.Obj(ref["native"])
		if _, err := tasks.ValidateNativeReceipt(ctx, r.Locations, task, native); err != nil {
			return "", "", err
		}
		assignment, report, err := worker.Store.HistoricalAssignment(value.String(ref["key"]), value.String(ref["fingerprint"]), native)
		if err != nil || !value.Equal(value.Obj(value.Obj(assignment["request"])["inputs"])["prose_candidate"], c) {
			return "", "", errors.Join(err, errors.New("historical prose assignment differs"))
		}
		reports = append(reports, report)
	}
	if err := validateFinalizerVerification(reports[1], reports[0]); err != nil {
		return "", "", err
	}
	original := value.Obj(reports[0]["prose_cleanup"])
	if original["baseline"] != refs["baseline"] || original["head"] != refs["head"] {
		return "", "", errors.New("original prose pins differ")
	}
	if original["output"] == nil {
		j, err := r.publicationJournal()
		if err != nil {
			return "", "", err
		}
		op, err := j.Load(value.String(value.Obj(prior["finalizer_completion"])["operation"]))
		if err != nil || op["status"] != "verified" || value.Obj(value.Obj(op["request"])["approved"])["commit"] != output {
			return "", "", errors.Join(err, errors.New("previous prose push unavailable"))
		}
	} else if original["output"] != output {
		return "", "", errors.New("original prose output differs")
	}
	if output == p.Head {
		return value.String(c["baseline"]), value.String(c["previous"]), nil
	}
	if _, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "rev-parse", "--verify", output+"^{commit}"); err != nil {
		return "", "", err
	}
	return output, value.MustDigest(proof), nil
}
