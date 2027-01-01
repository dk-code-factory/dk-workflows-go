package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const configurationAnswerKey = "go_configuration_answer"

// ConfigurationQuestion binds the exact proposal and repository context to a
// single retained workflow. The answer stores only a reference to that outcome.
func ConfigurationQuestion(id, repository, upstream string, a config.Admission, revisions value.Map, prior []any) value.Map {
	binding := value.Map{"workflow": id, "repository": repository, "upstream": upstream, "admission": a, "revisions": revisions}
	if len(prior) > 0 {
		binding["clarifications"] = prior
	}
	governing := value.MustDigest(binding)
	return value.Map{"question": "configuration-" + governing, "governing": governing, "revisions": revisions}
}

func readConfigurationProposal(w *tasks.Workflow, state, ref value.Map, id, ask, repository, upstream string) (config.Admission, value.Map, error) {
	raw, err := w.Outcome(value.Map{"result": ref})
	if err != nil {
		return config.Admission{}, nil, err
	}
	out, err := value.Object(raw)
	if err != nil {
		return config.Admission{}, nil, err
	}
	report := value.Obj(out["report"])
	a, err := config.DecodeAdmission(report["admission"])
	if err != nil {
		return a, nil, err
	}
	revisions := value.Obj(value.Obj(report["configuration_question"])["revisions"])
	for _, scope := range []string{"", repository, upstream} {
		if !value.Text(revisions[scope]) {
			return a, nil, errors.New("missing governing configuration scope")
		}
	}
	dialog := ConfigurationDialog{ID: id, Skill: "dk-workflows:dk-config", Ask: ask, Repository: repository, Upstream: upstream}
	prior, err := dialog.history(w, state)
	if err != nil {
		return a, nil, err
	}
	q := ConfigurationQuestion(id, repository, upstream, a, revisions, prior)
	if out["id"] != id || out["complete"] != false || report["kind"] != "propose" || report["applied"] != false || !value.Equal(q, report["configuration_question"]) ||
		a.Request != ask || a.Domain != "settings" || a.Scope != "" && a.Scope != repository {
		return a, nil, errors.New("configuration proposal or governing context changed")
	}
	return a, q, nil
}

func (m *Manager) answerConfiguration(ctx context.Context, id string, answer policies.Answer) (value.Map, error) {
	if !value.Text(answer.Statement) || !value.Text(answer.Interpretation) || !strings.Contains(answer.Statement, answer.Interpretation) {
		return nil, errors.New("configuration answers require an explicit sourced excerpt")
	}
	b, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		return nil, err
	}
	var run record
	if decodeRecord(b, &run) != nil || run.ID != id || run.State != "blocked" || (run.Input.Skill != "dk-workflows:dk-config" && run.Input.Skill != "dk-workflows:dk-preferences") || run.Input.Inputs["action"] != "request" {
		return nil, errors.New("configuration request is not awaiting approval")
	}
	repo, upstream, err := github.RepositoryContext(ctx, run.Input.Directory, "", run.Input.PR, "")
	if err != nil {
		return nil, err
	}
	w, err := tasks.OpenWorkflow(m.locations, id, run.Input.Directory)
	if err != nil {
		return nil, err
	}
	if err = w.ValidateLocalOriginals(ctx, m.locations); err != nil {
		return nil, err
	}
	err = w.PolicyControl(ctx, func(state value.Map) error {
		task := value.Obj(value.Obj(state["tasks"])[id])
		ref := value.Obj(task["result"])
		if state["state"] != "blocked" || task["state"] != "blocked" || value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(run.Input) {
			return errors.New("configuration workflow changed before approval")
		}
		if strings.HasPrefix(answer.Question, "configuration-clarify-") {
			dialog := ConfigurationDialog{ID: id, Skill: run.Input.Skill, Ask: run.Input.Request, Repository: repo, Upstream: upstream}
			return dialog.answer(w, state, ref, value.Obj(run.Result["report"]), answer)
		}
		if !answer.Permit || run.Input.Skill != "dk-workflows:dk-config" {
			return errors.New("configuration approval requires an explicit sourced permit")
		}
		a, q, err := readConfigurationProposal(w, state, ref, id, run.Input.Request, repo, upstream)
		if err != nil {
			return err
		}
		if q["question"] != answer.Question || q["governing"] != answer.Governing || !value.Equal(value.Obj(run.Result["report"])["admission"], value.Clone(a)) {
			return errors.New("approval does not match the retained configuration proposal")
		}
		record := value.Map{"version": 1, "outcome": ref, "question": answer.Question, "governing": answer.Governing, "statement": answer.Statement, "interpretation": answer.Interpretation, "permit": true}
		record["digest"] = value.MustDigest(record)
		if prior, ok := state[configurationAnswerKey]; ok && !value.Equal(prior, record) {
			return errors.New("configuration answer is immutable")
		}
		state[configurationAnswerKey] = record
		return nil
	})
	if err != nil {
		return nil, err
	}
	return m.StatusContext(ctx, id)
}

type ConfigurationPermit struct {
	Admission config.Admission
	Revisions value.Map
}

// ApprovedConfiguration retrieves only a previously answered immutable
// controller outcome. Native output and workflow inputs cannot supply a permit.
func ApprovedConfiguration(ctx context.Context, w *tasks.Workflow, id, ask, repository, upstream string) (*ConfigurationPermit, error) {
	return configurationPermit(ctx, w, id, ask, repository, upstream, true)
}

func configurationPermit(ctx context.Context, w *tasks.Workflow, id, ask, repository, upstream string, running bool) (*ConfigurationPermit, error) {
	if w == nil || filepath.Base(w.Root) != id {
		return nil, nil
	}
	var approved *ConfigurationPermit
	err := w.InspectPolicies(ctx, func(state value.Map) error {
		raw, ok := state[configurationAnswerKey]
		if !ok {
			return nil
		}
		row := value.Obj(value.Clone(raw))
		digest := row["digest"]
		delete(row, "digest")
		sourced := value.Equal(row["version"], 1) && value.Text(row["statement"]) && value.Text(row["interpretation"]) && strings.Contains(value.String(row["statement"]), value.String(row["interpretation"]))
		settled := value.Equal(row["version"], 2) && value.Text(row["input_digest"]) && row["input_digest"] == value.Obj(state["go_plugin_admission"])["input_digest"] && row["source"] == "apply_settled"
		if (running && state["state"] != "running") || digest != value.MustDigest(row) || row["permit"] != true || (!sourced && !settled) {
			return errors.New("invalid retained configuration permit")
		}
		a, q, err := readConfigurationProposal(w, state, value.Obj(row["outcome"]), id, ask, repository, upstream)
		if err != nil {
			return err
		}
		if row["question"] != q["question"] || row["governing"] != q["governing"] {
			return errors.New("configuration permit differs from the original proposal")
		}
		approved = &ConfigurationPermit{Admission: a, Revisions: value.Obj(q["revisions"])}
		return nil
	})
	return approved, err
}

type configurationBinding struct {
	directory, pr string
	admission     value.Map
}

// ApplyConfiguration resumes only the exact interactive proposal already approved
// by the user. The supplied admission is a comparison value, never a write input.
func (m *Manager) ApplyConfiguration(ctx context.Context, id, directory, pr string, admission value.Map) (value.Map, error) {
	if len(admission) == 0 {
		return nil, errors.New("original admission required")
	}
	return m.resume(ctx, id, tasks.Continuation{Retry: true}, &configurationBinding{directory, pr, admission})
}

// verify runs under the same run lock as the transition to queued.
func (b *configurationBinding) matches(r record) error {
	if r.Lifecycle != 1 || r.ServicePolicy != "" || r.Input.Skill != "dk-workflows:dk-config" || r.Input.Inputs["action"] != "request" || r.Input.PR != b.pr {
		return errors.New("expected an interactive configuration request for this PR context")
	}
	checkout, err := os.Stat(b.directory)
	if err != nil {
		return err
	}
	original, err := os.Stat(r.Input.Directory)
	if err != nil || !os.SameFile(checkout, original) {
		return errors.New("configuration checkout changed")
	}
	return nil
}
func (b *configurationBinding) verify(ctx context.Context, loc storage.Locations, r record) error {
	if err := b.matches(r); err != nil {
		return err
	}
	if b.admission == nil {
		return nil
	}
	repo, upstream, err := github.RepositoryContext(ctx, r.Input.Directory, "", b.pr, "")
	if err != nil {
		return err
	}
	w, err := tasks.OpenWorkflow(loc, r.ID, r.Input.Directory)
	if err != nil {
		return err
	}
	if err = w.ValidateLocalOriginals(ctx, loc); err != nil {
		return err
	}
	if err = w.InspectPolicies(ctx, func(state value.Map) error {
		if value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(r.Input) {
			return errors.New("configuration workflow input changed")
		}
		return nil
	}); err != nil {
		return err
	}
	permit, err := configurationPermit(ctx, w, r.ID, r.Input.Request, repo, upstream, false)
	if err != nil {
		return err
	}
	if permit == nil || !value.Equal(value.Clone(permit.Admission), b.admission) {
		return errors.New("configuration request requires the exact approved admission")
	}
	return nil
}

// applySettled runs under the original job lock. Only the immutable start
// input can authorize this transition. Re-enter the normal controller with
// the retained proposal so recovery uses the same checks and write journal.
func (m *Manager) applySettled(ctx context.Context, id string, in Input, result value.Map) (value.Map, error) {
	raw, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		return nil, err
	}
	var run record
	if decodeRecord(raw, &run) != nil || run.ID != id || run.State != "running" || run.ServicePolicy != "" || run.Input.ManagedWorkspace ||
		run.Input.Skill != "dk-workflows:dk-config" || run.Input.Inputs["action"] != "request" || run.Input.Inputs["apply_settled"] != true ||
		!value.Text(run.Input.Request) || run.Input.Request != in.Request || run.Input.Directory != in.Directory || run.Input.PR != in.PR {
		return nil, errors.New("missing original settled configuration authority")
	}
	w, err := tasks.OpenWorkflow(m.locations, id, run.Input.Directory)
	if err != nil {
		return nil, err
	}
	if err = w.ValidateLocalOriginals(ctx, m.locations); err != nil {
		return nil, err
	}
	repo, parent, err := github.RepositoryContext(ctx, in.Directory, "", in.PR, "")
	if err != nil {
		return nil, err
	}
	err = w.PolicyControl(ctx, func(state value.Map) error {
		digest := value.MustDigest(run.Input)
		task := value.Obj(value.Obj(state["tasks"])[id])
		if state["state"] != "blocked" || task["state"] != "blocked" || value.Obj(state["go_plugin_admission"])["input_digest"] != digest || state[configurationCancellation] != nil || state[configurationAnswerKey] != nil {
			return errors.New("configuration request changed before settlement")
		}
		ref := value.Obj(task["result"])
		admission, q, err := readConfigurationProposal(w, state, ref, id, run.Input.Request, repo, parent)
		if err != nil {
			return err
		}
		report := value.Obj(result["report"])
		if admission.Review == nil || !value.Equal(value.Clone(admission), value.Clone(report["admission"])) || !value.Equal(q, report["configuration_question"]) {
			return errors.New("settled configuration proposal changed")
		}
		permit := value.Map{"version": 2, "source": "apply_settled", "input_digest": digest, "outcome": ref, "question": q["question"], "governing": q["governing"], "permit": true}
		permit["digest"] = value.MustDigest(permit)
		state[configurationAnswerKey] = permit
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = w.Resume(ctx); err != nil {
		return nil, err
	}
	return m.runner(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), id, in)
}
