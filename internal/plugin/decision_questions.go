package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const decisionDialogs = "go_pr_decision_dialogs"

type DecisionDialog struct {
	Stage, PR, Snapshot string
}

func decisionRow(raw value.Map) (value.Map, error) {
	row := value.Obj(value.Clone(raw))
	digest := row["digest"]
	delete(row, "digest")
	if digest != value.MustDigest(row) {
		return nil, errors.New("damaged PR decision clarification")
	}
	return row, nil
}

func decisionQuestion(row value.Map) value.Map {
	prompt := value.Obj(row["prompt"])
	governing := value.MustDigest(prompt)
	return value.Map{"question": "pr-decision-" + governing, "governing": governing, "stage": prompt["stage"], "questions": prompt["questions"], "purpose": "clarification"}
}

// Read binds sourced answers to the original private workflow and the same
// governing evidence. A changed discussion needs a new assessment.
func (d DecisionDialog) Read(ctx context.Context, w *tasks.Workflow, loc storage.Locations) (value.Map, error) {
	answers := value.Map{}
	if w == nil {
		return answers, nil
	}
	err := w.InspectPolicies(ctx, func(m value.Map) error {
		for _, raw := range value.List(value.Obj(m[decisionDialogs])[d.Stage]) {
			row, err := decisionRow(value.Obj(raw))
			if err != nil {
				return err
			}
			prompt := value.Obj(row["prompt"])
			if prompt["stage"] != d.Stage || prompt["run"] != filepath.Base(w.Root) || prompt["pr"] != d.PR {
				return errors.New("PR decision clarification subject changed")
			}
			if prompt["snapshot"] != d.Snapshot || row["excerpt"] == nil {
				continue
			}
			native := value.Obj(prompt["native"])
			if _, err := tasks.ValidateNativeReceipt(ctx, loc, value.String(native["assignment"]), native); err != nil {
				return err
			}
			if !value.Text(row["excerpt"]) || !strings.Contains(value.String(row["statement"]), value.String(row["excerpt"])) {
				return errors.New("PR answer lacks its original statement")
			}
			q := decisionQuestion(row)
			answers["answer:"+value.String(q["governing"])] = value.Map{"body": row["excerpt"], "questions": q["questions"], "question": q["question"]}
		}
		return nil
	})
	return answers, err
}

func (d DecisionDialog) Ask(ctx context.Context, w *tasks.Workflow, questions []any, native value.Map) (value.Map, error) {
	if w == nil {
		return nil, nil
	}
	id := filepath.Base(w.Root)
	prompt := value.Map{"run": id, "stage": d.Stage, "pr": d.PR, "snapshot": d.Snapshot, "questions": questions, "native": native}
	row := value.Map{"prompt": prompt}
	q := decisionQuestion(row)
	err := w.PolicyControl(ctx, func(m value.Map) error {
		if value.Obj(m["go_plugin_admission"])["id"] != id {
			return nil
		}
		if m[decisionDialogs] == nil {
			m[decisionDialogs] = value.Map{}
		}
		dialogs := value.Obj(m[decisionDialogs])
		if dialogs == nil {
			return errors.New("damaged PR decision history")
		}
		history := value.List(dialogs[d.Stage])
		if len(history) > 0 {
			last, err := decisionRow(value.Obj(history[len(history)-1]))
			if err != nil {
				return err
			}
			if last["excerpt"] == nil {
				history = history[:len(history)-1]
			}
		}
		row["digest"] = value.MustDigest(row)
		dialogs[d.Stage] = append(history, row)
		return nil
	})
	return q, err
}

func pendingDecisionQuestions(m value.Map) ([]any, error) {
	dialogs := value.Obj(m[decisionDialogs])
	var stages []string
	for stage := range dialogs {
		stages = append(stages, stage)
	}
	sort.Strings(stages)
	var result []any
	for _, stage := range stages {
		history := value.List(dialogs[stage])
		if len(history) == 0 {
			return nil, errors.New("empty decision question history")
		}
		row, err := decisionRow(value.Obj(history[len(history)-1]))
		if err != nil {
			return nil, err
		}
		if row["excerpt"] == nil {
			result = append(result, decisionQuestion(row))
		}
	}
	return result, nil
}

func (m *Manager) answerDecision(ctx context.Context, id string, a policies.Answer) (value.Map, error) {
	if a.Permit || !value.Text(a.Interpretation) || !strings.Contains(a.Statement, a.Interpretation) {
		return nil, errors.New("PR decision clarification requires an exact excerpt and cannot grant permission")
	}
	data, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		return nil, err
	}
	var r record
	if decodeRecord(data, &r) != nil || r.ID != id || r.Lifecycle != 1 {
		return nil, errors.New("PR decision workflow unavailable")
	}
	if r.State != "blocked" && r.State != "failed" {
		return nil, errors.New("PR workflow is not awaiting clarification")
	}
	pr := r.Input.PR
	if r.DevelopmentPR != nil {
		pr = r.DevelopmentPR.URL
	}
	w, err := tasks.OpenWorkflow(m.locations, id, r.Input.Directory)
	if err != nil {
		return nil, err
	}
	err = w.PolicyControl(ctx, func(state value.Map) error {
		if value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(r.Input) || pr == "" {
			return errors.New("PR decision admission changed")
		}
		for stage, raw := range value.Obj(state[decisionDialogs]) {
			history := value.List(raw)
			if len(history) == 0 {
				continue
			}
			row, err := decisionRow(value.Obj(history[len(history)-1]))
			if err != nil {
				return err
			}
			q := decisionQuestion(row)
			if q["question"] != a.Question || q["governing"] != a.Governing {
				continue
			}
			prompt := value.Obj(row["prompt"])
			if prompt["run"] != id || prompt["pr"] != pr || prompt["stage"] != stage {
				return errors.New("PR decision question subject changed")
			}
			native := value.Obj(prompt["native"])
			if _, err = tasks.ValidateNativeReceipt(ctx, m.locations, value.String(native["assignment"]), native); err != nil {
				return err
			}
			if row["excerpt"] != nil && (row["excerpt"] != a.Interpretation || row["statement"] != a.Statement) {
				return errors.New("PR decision answer is immutable")
			}
			row["excerpt"], row["statement"] = a.Interpretation, a.Statement
			row["digest"] = value.MustDigest(row)
			history[len(history)-1] = row
			return nil
		}
		return errors.New("no matching PR decision question")
	})
	if err != nil {
		return nil, err
	}
	return m.StatusContext(ctx, id)
}

// Settled removes an obsolete unanswered question when a refreshed discussion
// resolved it independently. Earlier user answers remain immutable.
func (d DecisionDialog) Settled(ctx context.Context, w *tasks.Workflow) error {
	if w == nil {
		return nil
	}
	return w.PolicyControl(ctx, func(m value.Map) error {
		dialogs := value.Obj(m[decisionDialogs])
		rows := value.List(dialogs[d.Stage])
		if len(rows) == 0 {
			return nil
		}
		last, err := decisionRow(value.Obj(rows[len(rows)-1]))
		if err != nil {
			return err
		}
		if last["excerpt"] == nil {
			if len(rows) == 1 {
				delete(dialogs, d.Stage)
			} else {
				dialogs[d.Stage] = rows[:len(rows)-1]
			}
		}
		return nil
	})
}
