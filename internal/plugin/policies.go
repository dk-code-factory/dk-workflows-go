package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Answer records an explicit sourced clarification or exact scoped action
// permit. It does not resume or change accepted input/options.
func (m *Manager) Answer(ctx context.Context, id string, a policies.Answer) (value.Map, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("invalid workflow run id")
	}
	status, err := m.StatusContext(ctx, id)
	if err != nil {
		return nil, err
	}
	if status["state"] == "queued" || status["state"] == "running" {
		return nil, errors.New("wait for scoped clarification to finish admission before answering")
	}
	// Share the existing owner boundary with continuation. A status observed
	// before a concurrent resume is never authority to answer a running task.
	unlock, err := storage.TryLockExisting(filepath.Join(m.root, id, ".lock"))
	if err != nil {
		return nil, errors.New("workflow owner is active or unavailable; inspect status before answering")
	}
	defer unlock()
	if strings.HasPrefix(a.Question, "alternatives-") {
		return m.answerDevelopment(ctx, id, a)
	}
	current, err := m.policyRecord(id)
	if err != nil {
		return nil, err
	}
	if !terminal(current.State) {
		return nil, errors.New("workflow must stop before answering")
	}
	control, err := tasks.OpenWorkflow(m.locations, id, value.String(status["directory"]))
	if err != nil {
		return nil, err
	}
	state, err := m.retainedPolicies(ctx, current)
	if err != nil {
		return nil, err
	}
	// Original request stays in the existing immutable accepted run envelope.
	r, err := m.policyRecord(id)
	if err != nil {
		return nil, err
	}
	repository, upstream, err := github.RepositoryContext(ctx, r.Input.Directory, "", r.Input.PR, "")
	if err != nil {
		return nil, err
	}
	if r.Development != nil {
		if _, err = developmentRepository(*r.Development, r.DevelopmentPR, repository, upstream, ""); err != nil {
			return nil, err
		}
		repository, upstream = r.Development.Repository, r.Development.Upstream
	}
	if (policies.Resolver{Repository: repository, Directory: r.Input.Directory}).Identity() != state.Profile.Repository {
		return nil, errors.New("policy repository context changed")
	}
	directory := r.Input.Directory
	if r.Input.ManagedWorkspace {
		workspace, openErr := gitstate.OpenWorkspace(m.locations, id, directory, value.MustDigest(r.Input))
		if openErr != nil {
			return nil, openErr
		}
		if err = workspace.Check(ctx, "admission"); err != nil {
			return nil, err
		}
		root, pathErr := m.locations.Path("tasks")
		if pathErr != nil {
			return nil, pathErr
		}
		directory = filepath.Join(root, "managed-workspaces", id, "checkout")
	}
	if err = policies.AnswerQuestion(ctx, control, policies.Resolver{Locations: m.locations, Repository: repository, Upstream: upstream, Directory: directory}, a); err != nil {
		return nil, err
	}
	return m.StatusContext(ctx, id)
}

func (m *Manager) policyRecord(id string) (record, error) {
	var r record
	b, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		return r, err
	}
	if err = decodeRecord(b, &r); err != nil {
		return r, err
	}
	if r.ID != id || r.PolicyVersion != 1 {
		return r, errors.New("retained policy admission unavailable")
	}
	return r, nil
}

func (m *Manager) retainedPolicies(ctx context.Context, r record) (*policies.State, error) {
	return m.readRetainedPolicies(ctx, r, false)
}
func (m *Manager) readRetainedPolicies(ctx context.Context, r record, immediate bool) (*policies.State, error) {
	control, err := tasks.OpenWorkflow(m.locations, r.ID, r.Input.Directory)
	if err != nil {
		return nil, err
	}
	state, err := policies.ReadReportState(ctx, control, immediate)
	if err != nil {
		return nil, err
	}
	return validateRetainedPolicyProjection(r, state)
}

// RetainedDecisionPolicies validates the accepted envelope as well as routing
// history for the retained CLI entry. Original availability remains a selected
// consumer check; this read cannot authorize effects or change admission.
func RetainedDecisionPolicies(ctx context.Context, loc storage.Locations, id string) (*policies.State, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("invalid workflow run id")
	}
	control, err := tasks.OpenWorkflow(loc, id, "")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(control.Root, "run.json"))
	if err != nil {
		return nil, err
	}
	var r record
	if decodeRecord(b, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) || r.PolicyVersion != 1 {
		return nil, errors.New("damaged accepted policy envelope; preserve original evidence")
	}
	state, err := policies.ReadReportState(ctx, control, false)
	if err != nil {
		return nil, err
	}
	return validateRetainedPolicyProjection(r, state)
}

func validateRetainedPolicyProjection(r record, state *policies.State) (*policies.State, error) {
	if state.Profile.Request != value.Hash([]byte(r.Input.Request)) || value.MustDigest(state.Profile) != r.PolicyDigest {
		return nil, errors.New("retained policy projection differs from accepted original")
	}
	if r.PolicyDecisionVersion < 0 || r.PolicyDecisionVersion > 1 || state.Version != r.PolicyDecisionVersion {
		return nil, errors.New("retained decision history version differs from accepted original")
	}
	return state, nil
}

func (m *Manager) policyPublic(ctx context.Context, r record, result bool) (value.Map, error) {
	view := public(r, result)
	if r.PolicyVersion == 1 {
		state, err := m.retainedPolicies(ctx, r)
		if err != nil {
			return nil, err
		}
		view["decision_policies"] = value.Clone(state)
		control, err := tasks.OpenWorkflow(m.locations, r.ID, r.Input.Directory)
		if err != nil {
			return nil, err
		}
		view["decision_reports"] = value.Clone(policies.InspectReports(control, state))
	}
	if err := m.developmentStatus(ctx, r, view, false); err != nil {
		return nil, err
	}
	return view, nil
}
