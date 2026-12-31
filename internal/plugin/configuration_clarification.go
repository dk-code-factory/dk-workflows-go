package plugin

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const clarificationKey = "go_configuration_clarifications"

// ConfigurationDialog binds each question to its original request, checkout
// identities and all earlier excerpts. A clarification never grants a permit.
type ConfigurationDialog struct {
	ID, Skill, Ask, Repository, Upstream string
}

func (d ConfigurationDialog) Question(summary string, prior []any) value.Map {
	digest := value.MustDigest([]any{d, summary, prior})
	return value.Map{"question": "configuration-clarify-" + digest, "governing": digest, "purpose": "clarification"}
}

func (d ConfigurationDialog) questionAt(w *tasks.Workflow, ref value.Map, prior []any) (string, value.Map, error) {
	raw, err := w.Outcome(value.Map{"result": ref})
	if err != nil {
		return "", nil, err
	}
	out, err := value.Object(raw)
	if err != nil {
		return "", nil, err
	}
	report := value.Obj(out["report"])
	summary := value.String(report["summary"])
	q := d.Question(summary, prior)
	if out["id"] != d.ID || out["complete"] != false || report["applied"] != false || report["kind"] != "clarify" || !value.Text(summary) || !value.Equal(q, report["configuration_question"]) {
		return "", nil, errors.New("configuration clarification changed")
	}
	return summary, q, nil
}

func (d ConfigurationDialog) history(w *tasks.Workflow, state value.Map) ([]any, error) {
	prior := []any{}
	raw, exists := state[clarificationKey]
	if exists && value.List(raw) == nil {
		return nil, errors.New("invalid configuration clarification history")
	}
	for _, item := range value.List(raw) {
		row := value.Obj(value.Clone(item))
		digest := row["digest"]
		delete(row, "digest")
		if !value.Text(row["statement"]) || !value.Text(row["excerpt"]) || !strings.Contains(value.String(row["statement"]), value.String(row["excerpt"])) || digest != value.MustDigest(row) {
			return nil, errors.New("damaged configuration clarification")
		}
		summary, q, err := d.questionAt(w, value.Obj(row["outcome"]), prior)
		if err != nil {
			return nil, err
		}
		if row["question"] != q["question"] {
			return nil, errors.New("configuration clarification order changed")
		}
		prior = append(prior, value.Map{"question": summary, "excerpt": row["excerpt"]})
	}
	return prior, nil
}

// Read returns nil for invocations outside a retained top-level plugin request.
func (d ConfigurationDialog) Read(ctx context.Context, w *tasks.Workflow) ([]any, error) {
	if w == nil || filepath.Base(w.Root) != d.ID {
		return nil, nil
	}
	var prior []any
	err := w.InspectPolicies(ctx, func(state value.Map) error {
		admission := value.Obj(state["go_plugin_admission"])
		if admission["id"] != d.ID || admission["skill"] != d.Skill {
			return nil
		}
		var err error
		prior, err = d.history(w, state)
		return err
	})
	return prior, err
}

func (d ConfigurationDialog) answer(w *tasks.Workflow, state, ref, report value.Map, a policies.Answer) error {
	if a.Permit || state[configurationAnswerKey] != nil {
		return errors.New("a clarification cannot authorize an operation")
	}
	prior, err := d.history(w, state)
	if err != nil {
		return err
	}
	rows := value.List(state[clarificationKey])
	repeat := len(rows) > 0 && value.Equal(value.Obj(rows[len(rows)-1])["outcome"], ref)
	if repeat {
		prior = prior[:len(prior)-1]
	}
	summary, q, err := d.questionAt(w, ref, prior)
	if err != nil {
		return err
	}
	if summary != report["summary"] || !value.Equal(q, report["configuration_question"]) || a.Question != q["question"] || a.Governing != q["governing"] {
		return errors.New("answer does not match the retained clarification")
	}
	row := value.Map{"outcome": ref, "question": a.Question, "statement": a.Statement, "excerpt": a.Interpretation}
	row["digest"] = value.MustDigest(row)
	if repeat {
		if !value.Equal(row, rows[len(rows)-1]) {
			return errors.New("configuration clarification is immutable")
		}
		return nil
	}
	state[clarificationKey] = append(rows, row)
	return nil
}
