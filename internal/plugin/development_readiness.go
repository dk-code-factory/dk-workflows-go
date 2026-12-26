package plugin

import (
	"context"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type developmentSetupBlockedKey struct{}

// DevelopmentSetupBlocksWork is set by the manager for reconciliation of an
// associated PR after positive setup blockers were observed.
func DevelopmentSetupBlocksWork(ctx context.Context) bool {
	return ctx.Value(developmentSetupBlockedKey{}) == true
}

// Status reports a retained result only as last verified. An owning resume
// revalidates the selected review/validation evidence and can redraft.
func (m *Manager) observeDevelopmentReadyStatus(ctx context.Context, r record, result value.Map) {
	if r.Input.Development == nil || !r.Input.Development.ManageReadiness || r.DevelopmentPR == nil {
		return
	}
	out := value.Obj(result["result"])
	report := value.Obj(out["report"])
	ready := value.Obj(report["readiness"])
	if report["ready"] != true {
		return
	}
	result["result"] = value.Clone(out)
	projected := value.Obj(value.Obj(result["result"])["report"])
	projected["ready_at_completion"] = true
	projected["ready"] = nil
	// A continuation keeps its previous result for recovery. Until it has
	// completed, the original receipt describes only the earlier iteration.
	if r.State != "succeeded" {
		value.Obj(result["result"])["complete"] = false
		return
	}
	prior := value.Obj(ready["receipt"])
	checked, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	repository := r.DevelopmentPR.Repository
	if repository == "" {
		repository = r.Development.Repository
	}
	api := m.api(repository, r.Input.Directory)
	pin, err := github.ObserveLifecycle(checked, api, repository, r.DevelopmentPR.URL)
	disposition := "unavailable"
	if err == nil {
		disposition = "stale"
		p := pin.Pull
		projected["observed_pr_draft"] = p.Draft
		if !p.Draft && p.Head == prior["head"] && p.Base == prior["base"] && p.BaseTip == prior["target"] {
			state, stateErr := github.ObserveDraftState(checked, api, p)
			if stateErr != nil {
				disposition = "unavailable"
			} else if state.Node == prior["node"] && state.Latest().ID == prior["event"] {
				disposition = "last_verified_head"
			}
		}
	} else {
		switch github.LifecycleDisposition(err)["code"] {
		case "pr_closed", "pr_merged", "branch_deleted", "head_changed", "base_changed", "target_changed", "draft_changed":
			disposition = "stale"
		}
	}
	projected["readiness_observation"] = disposition
	if disposition == "stale" {
		projected["ready"] = false
		value.Obj(result["result"])["complete"] = false
	}
}
