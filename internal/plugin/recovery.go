package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ServiceRecord distinguishes a reservation without an envelope from a
// damaged admission. Only the original manager may continue an existing job.
func (m *Manager) ServiceRecord(ctx context.Context, id string, in Input) (state, pr string, err error) {
	if _, ok := servicepolicy.Bound(m.ctx); !ok || !runID.MatchString(id) {
		return "", "", errors.New("service binding required")
	}
	data, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if os.IsNotExist(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var r record
	if decodeRecord(data, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) || r.Lifecycle != 1 || !value.Equal(in, r.Input) {
		return "", "", errors.New("service workflow admission changed")
	}
	if err := m.checkServiceRecord(ctx, r); err != nil {
		return "", "", err
	}
	control, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err != nil {
		return "", "", err
	}
	snapshot, err := control.ReadAdmission(ctx)
	if err != nil {
		return "", "", err
	}
	scope := value.Obj(snapshot["go_plugin_admission"])
	if scope["id"] != id || scope["input_digest"] != value.MustDigest(in) || scope["directory"] != in.Directory || scope["skill"] != in.Skill {
		return "", "", errors.New("retained service workflow scope changed")
	}
	if r.DevelopmentPR != nil {
		pr = r.DevelopmentPR.URL
	}
	return r.State, pr, nil
}

// RunReserved never supplies retry, recovery-claim or budget overrides.
func (m *Manager) RunReserved(ctx context.Context, id string, in Input, admitted bool, bind func() error) (value.Map, error) {
	if bind == nil {
		return nil, errors.New("missing durable admission callback")
	}
	state, _, err := m.ServiceRecord(ctx, id, in)
	if err != nil {
		return nil, err
	}
	if state == "" {
		if admitted {
			return nil, errors.New("admitted service workflow is missing")
		}
		result, err := m.start(ctx, in, id, bind)
		if err == nil && result["id"] != id {
			return nil, errors.New("another workflow already owns the development intent")
		}
		return result, err
	}
	if err := bind(); err != nil {
		return nil, err
	}
	switch state {
	case "queued", "running", "interrupted":
		return m.Resume(ctx, id, tasks.Continuation{})
	default:
		return m.StatusContext(ctx, id)
	}
}

// ServiceBlocker exposes only a retained prerequisite and bounded product
// questions to the private operator. It never reopens a workflow for work.
func ServiceBlocker(loc storage.Locations, id string) value.Map {
	if !runID.MatchString(id) {
		return nil
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil
	}
	data, _, err := storage.ReadRegular(filepath.Join(root, "plugin-runs", id, "run.json"), 8<<20)
	var r record
	if err != nil || decodeRecord(data, &r) != nil || r.ID != id || r.ServicePolicy == "" || r.State != "blocked" && r.State != "failed" {
		return nil
	}
	report := value.Obj(r.Result["report"])
	stage := value.String(report["prerequisite"])
	if strings.Contains(r.Error, "budget exhausted") {
		stage = "budget"
	}
	if stage == "" || len(stage) > 128 {
		return nil
	}
	result := value.Map{"prerequisite": stage}
	if stage == "product-decision" {
		questions := value.List(report["questions"])
		if raw, err := value.Canonical(questions); err == nil && len(raw) <= 16<<10 {
			result["questions"] = questions
		}
	}
	return result
}
