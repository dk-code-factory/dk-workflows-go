package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Answer records an explicit user clarification. It neither resumes the run nor
// authorizes a source edit/publication, and cannot change accepted input/options.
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
	if strings.HasPrefix(a.Question, "alternatives-") {
		return m.answerDevelopment(ctx, id, a)
	}
	control, err := tasks.OpenWorkflow(m.locations, id, value.String(status["directory"]))
	if err != nil {
		return nil, err
	}
	state, err := policies.Read(ctx, control)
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
	if err = policies.AnswerQuestion(ctx, control, policies.Resolver{Locations: m.locations, Repository: repository, Upstream: upstream, Directory: r.Input.Directory}, a); err != nil {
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
	read := policies.Read
	if immediate {
		read = policies.TryRead
	}
	state, err := read(ctx, control)
	if err != nil {
		return nil, err
	}
	if state.Profile.Request != value.Hash([]byte(r.Input.Request)) || value.MustDigest(state.Profile) != r.PolicyDigest {
		return nil, errors.New("retained policy projection differs from accepted original")
	}
	return state, nil
}
