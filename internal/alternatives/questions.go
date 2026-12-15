package alternatives

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SelectionQuestion lives in the existing Workflow control. Its governing hash
// binds requirements, compared options and the original settled choice. It is
// private evidence, separate from the immutable admitted decision-policy profile.
type SelectionQuestion struct {
	ID            string           `json:"id"`
	Governing     string           `json:"governing"`
	Requirements  string           `json:"requirements"`
	Task          string           `json:"task"`
	Options       []string         `json:"options"`
	Previous      string           `json:"previous,omitempty"`
	PreviousProof string           `json:"previous_proof,omitempty"`
	Answer        *policies.Answer `json:"answer,omitempty"`
}

func selectionQuestion(task, requirements string, compared value.Map, previous, previousProof string) SelectionQuestion {
	q := SelectionQuestion{Requirements: requirements, Task: task, Options: []string{}, Previous: previous, PreviousProof: previousProof}
	for _, raw := range value.List(compared["solutions"]) {
		m := value.Obj(raw)
		if m["feasible"] == true {
			q.Options = append(q.Options, value.String(m["id"]))
		}
	}
	governing := value.Map{"task": task, "requirements": requirements, "comparison": compared, "previous": previous}
	if previousProof != "" {
		governing["previous_proof"] = previousProof
	}
	q.Governing = value.MustDigest(governing)
	q.ID = "alternatives-" + q.Governing[:32]
	return q
}

func VerifySelectionAuthority(q SelectionQuestion, task, requirements string, compared value.Map, previous, previousProof string) error {
	expected := selectionQuestion(task, requirements, compared, previous, previousProof)
	answer := q.Answer
	q.Answer = nil
	if !value.Equal(q, expected) || answer == nil {
		return errors.New("selection lost its original applicable question")
	}
	return validateSelectionAnswer(expected, *answer)
}

// ValidateSelectionQuestions never treats a present damaged collection as
// initial absence. Callers may inspect it, but cannot reconstruct its answers.
func ValidateSelectionQuestions(m value.Map) error {
	raw, present := m["go_issue_alternatives_questions"]
	if !present {
		return nil
	}
	questions := value.Obj(raw)
	if questions == nil {
		return errors.New("damaged alternatives question collection; preserve original evidence")
	}
	for id, raw := range questions {
		var q SelectionQuestion
		if err := policies.Decode(raw, &q); err != nil {
			return errors.New("damaged alternatives question collection; preserve original evidence")
		}
		if len(q.Governing) != 64 || id != q.ID || q.ID != "alternatives-"+q.Governing[:32] || !value.Text(q.Task) || !value.Text(q.Requirements) || q.Options == nil || q.PreviousProof != "" && len(q.PreviousProof) != 64 {
			return errors.New("damaged alternatives question collection; preserve original evidence")
		}
		seen := map[string]bool{}
		for _, option := range q.Options {
			if option == "" || seen[option] {
				return errors.New("damaged alternatives question collection; preserve original evidence")
			}
			seen[option] = true
		}
		if q.Answer != nil {
			if err := validateSelectionAnswer(q, *q.Answer); err != nil {
				return err
			}
		}
	}
	return nil
}

func SelectionAnswer(ctx context.Context, w *tasks.Workflow, task, requirements string, compared value.Map, previous, previousProof string) (SelectionQuestion, error) {
	q := selectionQuestion(task, requirements, compared, previous, previousProof)
	err := w.PolicyControl(ctx, func(m value.Map) error {
		if err := ValidateSelectionQuestions(m); err != nil {
			return err
		}
		questions := value.Obj(m["go_issue_alternatives_questions"])
		if questions == nil {
			questions = value.Map{}
		}
		if raw, ok := questions[q.ID]; ok {
			var old SelectionQuestion
			if err := policies.Decode(raw, &old); err != nil {
				return err
			}
			answer := old.Answer
			old.Answer = nil
			if !value.Equal(old, q) {
				return errors.New("damaged alternatives question")
			}
			q.Answer = answer
			if answer != nil {
				if err := validateSelectionAnswer(q, *answer); err != nil {
					return err
				}
			}
		} else {
			questions[q.ID] = q
			m["go_issue_alternatives_questions"] = questions
		}
		return nil
	})
	return q, err
}

func validateSelectionAnswer(q SelectionQuestion, a policies.Answer) error {
	if a.Question != q.ID || a.Governing != q.Governing || a.Source != value.Hash([]byte(a.Statement)) || len(a.Statement) > 4096 || strings.TrimSpace(a.Statement) == "" || !strings.Contains(a.Statement, a.Interpretation) {
		return errors.New("selection answer requires the exact sourced question and governing evidence")
	}
	for _, id := range q.Options {
		if id == a.Interpretation {
			return nil
		}
	}
	return errors.New("selection answer must name one feasible compared option exactly")
}

func AnswerSelection(ctx context.Context, w *tasks.Workflow, requirements string, a policies.Answer) error {
	if a.Source == "" {
		a.Source = value.Hash([]byte(a.Statement))
	}
	return w.PolicyControl(ctx, func(m value.Map) error {
		if err := ValidateSelectionQuestions(m); err != nil {
			return err
		}
		questions := value.Obj(m["go_issue_alternatives_questions"])
		raw, ok := questions[a.Question]
		if !ok {
			return errors.New("unknown alternatives selection question")
		}
		var q SelectionQuestion
		if err := policies.Decode(raw, &q); err != nil {
			return err
		}
		if q.Requirements != requirements {
			return errors.New("selection requirements changed; reassess before answering")
		}
		if err := validateSelectionAnswer(q, a); err != nil {
			return err
		}
		if q.Answer != nil && !value.Equal(q.Answer, a) {
			return errors.New("selection answer is immutable; reassess changed requirements explicitly")
		}
		q.Answer = &a
		questions[q.ID] = q
		m["go_issue_alternatives_questions"] = questions
		return nil
	})
}
