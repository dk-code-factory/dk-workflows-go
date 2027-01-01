package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ForkReviewReference locates an original interactive review for resumption.
// Its result is advisory. Only the incoming controller can authorize dispatch.
func ForkReviewReference(ctx context.Context, loc storage.Locations, ref, directory, repo, pr string) (string, Input, value.Map, error) {
	id := ref
	if filepath.IsAbs(ref) {
		id = filepath.Base(filepath.Dir(ref))
	}
	invalid := errors.New("restore the original completed incoming review and native task evidence")
	if !runID.MatchString(id) {
		return "", Input{}, nil, invalid
	}
	w, err := tasks.OpenWorkflow(loc, id, directory)
	if err != nil {
		return "", Input{}, nil, err
	}
	path := filepath.Join(w.Root, "run.json")
	if ref != id && ref != path {
		return "", Input{}, nil, invalid
	}
	unlock, err := storage.TryLockExisting(filepath.Join(w.Root, ".lock"))
	if err != nil {
		return "", Input{}, nil, err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return "", Input{}, nil, err
	}
	var r record
	if decodeRecord(data, &r) != nil || r.ID != id || r.Schema != 1 || r.Lifecycle != 1 || r.State != "succeeded" || r.ServicePolicy != "" || r.Development != nil || r.Input.Skill != "dk-workflows:dk-pr-review" || r.Input.PR != pr || r.Input.ManagedWorkspace || r.Input.Inputs["analysis_only"] == true {
		return "", Input{}, nil, invalid
	}
	dir, err := filepath.EvalSymlinks(directory)
	if err != nil || dir != r.Input.Directory {
		return "", Input{}, nil, invalid
	}
	state, err := w.ReadAdmission(ctx)
	if err != nil {
		return "", Input{}, nil, err
	}
	admission := value.Obj(state["go_plugin_admission"])
	if state["state"] != "succeeded" || admission["id"] != id || admission["directory"] != dir || admission["skill"] != r.Input.Skill || admission["input_digest"] != value.MustDigest(r.Input) {
		return "", Input{}, nil, invalid
	}
	if r.PolicyVersion == 1 {
		policy, err := RetainedDecisionPolicies(ctx, loc, id)
		if err != nil || policy.Profile.Repository != repo {
			return "", Input{}, nil, errors.Join(invalid, err)
		}
		r.Input.SelectedPolicies = policy.Profile
	} else if r.PolicyVersion != 0 || r.Input.DecisionPolicies != nil {
		return "", Input{}, nil, invalid
	}
	terminal, err := w.Completed(ctx)
	if err != nil {
		return "", Input{}, nil, err
	}
	result, err := value.Object(terminal)
	if err != nil || result["id"] != id || result["complete"] != true || !value.Equal(result, r.Result) {
		return "", Input{}, nil, invalid
	}
	var report value.Map
	native, managed := false, false
	for key, raw := range value.Obj(state["tasks"]) {
		row := value.Obj(raw)
		if row["state"] != "succeeded" {
			return "", Input{}, nil, invalid
		}
		data, err := w.Outcome(row)
		if err != nil {
			return "", Input{}, nil, err
		}
		out, err := value.Object(data)
		if err != nil || out["id"] != key || out["complete"] != true {
			return "", Input{}, nil, invalid
		}
		consumed := value.Obj(row["consumed"])
		native = native || consumed["native_receipt_required"] == true
		managed = managed || value.Text(consumed["managed_key"])
		if consumed["live_check"] == "fork-ci" {
			if report != nil || out["live_check"] != "fork-ci" || out["state"] != "succeeded" {
				return "", Input{}, nil, invalid
			}
			for _, item := range value.List(value.Obj(result["report"])["tasks"]) {
				child := value.Obj(item)
				if child["id"] == key && child["complete"] == true && child["live_check"] == "fork-ci" && value.Equal(child["report"], out["report"]) {
					report = value.Obj(out["report"])
				}
			}
			if report == nil {
				return "", Input{}, nil, invalid
			}
		}
	}
	if !native && !managed || report["status"] != "verified" || report["pr"] != pr || !value.Text(report["context_digest"]) || !value.Text(report["review_digest"]) {
		return "", Input{}, nil, invalid
	}
	if err = w.ValidateLocalOriginals(ctx, loc); err != nil {
		return "", Input{}, nil, err
	}
	if managed {
		store, err := tasks.New(loc, repo, pr, dir)
		if err != nil {
			return "", Input{}, nil, err
		}
		if err = w.ValidateManagedOriginals(ctx, store); err != nil {
			return "", Input{}, nil, err
		}
	}
	return id, r.Input, report, nil
}
