package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const configurationCancellation = "go_configuration_cancellation"

// ConfigurationControl addresses only retained interactive configuration
// requests. Resumption checks the binding under the normal scheduler lock.
func (m *Manager) ConfigurationControl(ctx context.Context, id, dir, pr, action string, answer policies.Answer, reason string) (value.Map, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("invalid configuration workflow ID")
	}
	binding := configurationBinding{directory: dir, pr: pr}
	if action == "resume" {
		return m.resume(ctx, id, tasks.Continuation{Retry: true}, &binding)
	}
	path := filepath.Join(m.root, id)
	if action != "status" {
		unlock, err := storage.TryLockExisting(filepath.Join(path, ".lock"))
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	raw, err := os.ReadFile(filepath.Join(path, "run.json"))
	if err != nil {
		return nil, err
	}
	var r record
	if decodeRecord(raw, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) {
		return nil, errors.New("invalid configuration workflow")
	}
	if err = binding.matches(r); err != nil {
		return nil, err
	}
	switch action {
	case "status":
		return m.StatusContext(ctx, id)
	case "ask", "context", "admission", "question":
		w, err := tasks.OpenWorkflow(m.locations, id, r.Input.Directory)
		if err != nil {
			return nil, err
		}
		result := value.Map{"id": id}
		err = w.InspectPolicies(ctx, func(state value.Map) error {
			if value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(r.Input) {
				return errors.New("configuration workflow input changed")
			}
			switch action {
			case "context":
				result["context"] = value.Map{"directory": r.Input.Directory, "pr": r.Input.PR, "skill": r.Input.Inputs["skill"]}
			case "ask":
				repo, upstream, err := github.RepositoryContext(ctx, r.Input.Directory, "", pr, "")
				if err != nil {
					return err
				}
				dialog := ConfigurationDialog{ID: id, Skill: r.Input.Skill, Ask: r.Input.Request, Repository: repo, Upstream: upstream}
				prior, err := dialog.history(w, state)
				if err != nil {
					return err
				}
				result["ask"], result["clarifications"] = r.Input.Request, prior
			default:
				ref := value.Obj(value.Obj(state["tasks"])[id])
				if saved := value.Obj(state[configurationAnswerKey]); saved != nil {
					ref = value.Map{"result": saved["outcome"]}
				}
				data, err := w.Outcome(ref)
				if err != nil {
					return err
				}
				outcome, err := value.Object(data)
				if err != nil || outcome["id"] != id {
					return errors.New("invalid configuration outcome")
				}
				report := value.Obj(outcome["report"])
				key := action
				if key == "question" {
					key = "configuration_question"
				}
				result[action] = report[key]
			}
			return nil
		})
		return result, err
	case "answer":
		if !strings.HasPrefix(answer.Question, "configuration-") {
			return nil, errors.New("configuration question required")
		}
		return m.answerConfiguration(ctx, id, answer)
	case "cancel":
		if !value.Text(reason) || len(reason) > 4096 || r.State != "blocked" && r.State != "canceled" {
			return nil, errors.New("cancellation requires a blocked request and reason")
		}
		w, err := tasks.OpenWorkflow(m.locations, id, r.Input.Directory)
		if err != nil {
			return nil, err
		}
		err = w.PolicyControl(ctx, func(state value.Map) error {
			if value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(r.Input) {
				return errors.New("configuration admission changed")
			}
			if state["state"] == "canceled" && state[configurationCancellation] == reason {
				return nil
			}
			if r.State != "blocked" || state["state"] != "blocked" || state[configurationCancellation] != nil {
				return errors.New("configuration request already advanced")
			}
			state[configurationCancellation] = reason
			state["state"] = "canceled"
			return nil
		})
		if err != nil {
			return nil, err
		}
		if r.State != "canceled" {
			r.State, r.Error, r.Updated = "canceled", reason, time.Now().UTC()
			if err = storage.Write(filepath.Join(path, "run.json"), r); err != nil {
				return nil, err
			}
		}
		return m.policyPublic(ctx, r, true)
	default:
		return nil, errors.New("unknown configuration control")
	}
}

type ConfigurationFilter struct {
	PR, State, Before string
	Limit             int
}

func (f ConfigurationFilter) matches(r record) bool {
	return r.Schema == 1 && r.Lifecycle == 1 && r.ServicePolicy == "" && r.Input.Skill == "dk-workflows:dk-config" && r.Input.Inputs["action"] == "request" && (f.PR == "" || f.PR == r.Input.PR) && (f.State == "" || f.State == r.State)
}

// ListConfiguration returns only interactive request routing fields. The
// recorded state is read without refreshing PRs or changing a running record.
func (m *Manager) ListConfiguration(ctx context.Context, dir string, f ConfigurationFilter) (value.Map, error) {
	if dir == "" || f.Limit < 1 || f.Limit > 100 || f.State != "" && !validState(f.State) {
		return nil, errors.New("select a checkout, valid workflow state and limit 1..100")
	}
	rows, next, err := m.listPage(ctx, dir, "", f.Before, f.Limit, &f)
	if err != nil {
		return nil, err
	}
	return value.Map{"requests": rows, "next_before": next}, nil
}
