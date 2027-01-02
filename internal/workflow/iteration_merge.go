package workflow

import (
	"context"
	"errors"
	"maps"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Admit the combined instruction only at the outer lifecycle boundary. The
// routed plan sees the assignment but cannot delegate its publication grant.
func (r *Runtime) mergeAfter(ctx context.Context, req Request) (Outcome, error) {
	blocked := Outcome{ID: req.ID, State: "blocked"}
	if _, service := servicepolicy.Bound(ctx); service {
		return blocked, errors.New("service jobs require their own delivery policy")
	}
	original, err := plugin.RetainedMergeAdmission(ctx, r.Locations, req.ID, r.Directory)
	grant := value.Obj(req.Inputs["merge_after"])
	if err != nil || original.PR != r.PR || original.Skill != req.Invocation.Skill ||
		original.Request != req.Invocation.Instructions || !value.Equal(grant, original.Inputs["merge_after"]) ||
		!value.Equal(value.Merge(value.Map{}, original.Options), value.Merge(value.Map{}, req.Invocation.Options)) ||
		req.Inputs["analysis_only"] == true || req.Inputs["publication"] != nil || original.ManagedWorkspace && r.Workspace == nil {
		return blocked, errors.Join(err, errors.New("merge_after differs from original PR admission"))
	}
	req.Inputs = maps.Clone(req.Inputs)
	delete(req.Inputs, "merge_after")
	child := req
	child.ID += "/merge-after"
	child.Invocation = config.Invocation{Skill: publishSkill, Required: true, Instructions: original.Request, Agent: req.Invocation.Agent}
	child.Inputs = value.Map{}
	journal, err := r.publicationJournal()
	if err != nil {
		return blocked, err
	}
	rows, err := journal.Operations(r.PR)
	if err != nil {
		return blocked, err
	}
	retained, status, err := retainedIterationMerge(rows, child.ID, grant)
	if err != nil {
		return blocked, err
	}
	out := complete(req, value.Map{"reconciled_merge": true})
	payload := retained
	// A dispatched operation may already have closed the PR. Reconcile it
	// without executing the plan again or generating a new intent.
	if retained == nil || status == "prepared" {
		req.combinedMerge = true
		out, err = r.Engine.execute(ctx, req, nil)
		if err != nil || !outcomeSatisfied(out) {
			return out, err
		}
		if len(fixFindings(out)) != 0 || fixConcerns(out) || partialIncomingCoverage(out) {
			return out, errors.New("incomplete coverage or findings prevent requested merge")
		}
		pull, err := r.pull(ctx)
		if err != nil {
			return out, err
		}
		payload = iterationMergePayload(grant, value.Map{"head": pull.Head, "base": pull.Base, "target": pull.BaseTip})
		if pull.URL != r.PR || pull.Draft || retained != nil && !value.Equal(payload, retained) {
			return out, errors.New("requested merge requires the current non-draft PR and unchanged prepared revision")
		}
	}
	if _, err := explicitPublicationPayload(r.PR, payload); err != nil {
		return out, err
	}
	result, err := r.publishAuthorizedPR(ctx, child, "merge-pr", payload)
	out.Report = maps.Clone(out.Report)
	if out.Report == nil {
		out.Report = value.Map{}
	}
	out.Report["requested_merge"] = result.Report
	if err != nil || !outcomeSatisfied(result) {
		out.Complete = false
		out.Report["complete"] = false
		out.State = "blocked"
	}
	return out, err
}

func iterationMergePayload(grant, pin value.Map) value.Map {
	payload := value.Map{"pr": grant["pr"], "kind": "merge-pr", "authorize_merge": true, "head": pin["head"], "base": pin["base"], "target": pin["target"]}
	if grant["method"] != nil {
		payload["method"] = grant["method"]
	}
	return payload
}

func retainedIterationMerge(rows []value.Map, id string, grant value.Map) (value.Map, string, error) {
	var retained value.Map
	var status string
	for _, row := range rows {
		a := value.Obj(value.Obj(row["request"])["approved"])
		authority := value.Obj(a["publication_authority"])
		if authority["run"] != id {
			continue
		}
		payload := iterationMergePayload(grant, a)
		if retained != nil || authority["intent"] != value.MustDigest(payload) || !publicationPayloadMatches(payload, a) {
			return nil, "", errors.New("ambiguous or changed requested merge operation")
		}
		retained, status = payload, value.String(row["status"])
	}
	return retained, status, nil
}
