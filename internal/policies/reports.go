package policies

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DecisionReport is private caller output, derived from the original question.
// It is never a publication payload or a new persisted question/report store.
type DecisionReport struct {
	Applicability *Assessment `json:"applicability,omitempty"`
	Question      string      `json:"question"`
	Governing     string      `json:"governing"`
	Purpose       string      `json:"purpose"`
	State         string      `json:"state"`
	Proposal      string      `json:"proposal"`
	Rule          Binding     `json:"rule"`
	Scope         Context     `json:"scope"`
	Consequences  string      `json:"consequences"`
	Options       []string    `json:"options"`
	Answer        *Answer     `json:"answer,omitempty"`
	Original      string      `json:"answer_original,omitempty"`
	EvidenceError string      `json:"evidence_error,omitempty"`
}

// Reports keeps stable identity/order across status polls and fresh sessions.
// Retained answers are historical until the actual consumer rechecks all current
// authority and consumed evidence; reporting alone cannot release work.
func (s *State) Reports() []DecisionReport {
	ids := make([]string, 0, len(s.Questions))
	for id := range s.Questions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	reports := make([]DecisionReport, 0, len(ids))
	for _, id := range ids {
		q := s.Questions[id]
		var rule Binding
		for _, b := range s.Profile.Bindings {
			if b.Policy.ID == q.Policy {
				rule = b
			}
		}
		r := DecisionReport{Question: q.ID, Governing: q.Governing, Purpose: "clarification", State: "unresolved", Proposal: q.Text, Rule: rule, Scope: q.Scope, Answer: q.Answer, Original: q.AnswerOriginal,
			Consequences: "Clarifies this exact scope only. Action permission and explicit continuation remain separate; unrelated eligible work can continue.",
			Options:      []string{"Answer with the exact original user statement and an interpretation quoted from it.", "Leave unresolved and continue unrelated eligible work.", "Cancel the workflow to stop all new work."}}
		if q.Purpose == "action" {
			r.Purpose = "action"
			r.Proposal = fmt.Sprintf("Permit %s for the exact retained effects and scope", q.Scope.Boundary)
			r.Consequences = "permit:true covers only this boundary, paths, change kinds, content, modes and consumed evidence. Current checks still precede effects. Answering does not resume, authorize a retry/recovery, or waive other gates. Unrelated eligible work can continue."
			r.Options = []string{"Answer permit:true with the exact original user statement to permit this scope.", "Answer permit:false to retain the restriction; accepted answers are immutable.", "Leave unresolved, continue unrelated eligible work, or cancel the workflow."}
			if assessment, exists := s.Assessments[assessmentKey(q.Policy, q.Scope)]; exists {
				copy := assessment
				r.Applicability = &copy
			}
		}
		if q.Answer != nil {
			r.State = "answered"
			r.Options = []string{"Explicitly resume the accepted request; current checks and any separate retry/recovery admission still apply.", "Inspect the exact retained answer and original reference.", "Cancel the workflow to stop new work."}
			if q.Purpose == "action" && !q.Answer.Permit {
				r.State = "withheld"
				r.Options = []string{"Keep this restriction and continue unrelated eligible work.", "Use a separately authorized request if the accepted authority must change; this answer is immutable.", "Cancel the workflow to stop new work."}
			}
		}
		reports = append(reports, r)
	}
	return reports
}

type answerOriginal struct {
	Version int    `json:"version"`
	Scope   string `json:"scope"`
	Answer  Answer `json:"answer"`
}

// MaxAnswerBytes includes canonical JSON expansion of both 4096-byte excerpts
// (up to six bytes per source byte), identities, scope digest and the final LF.
// The same bound applies before persistence and when reading original evidence.
const MaxAnswerBytes = 64 << 10

func answerPath(w *tasks.Workflow, q Question) string {
	return filepath.Join(w.Root, "decision-answers", q.ID+".json")
}

func checkAnswerDirectory(w *tasks.Workflow, create bool) error {
	directory := filepath.Join(w.Root, "decision-answers")
	if create {
		if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("original answer directory must be a private regular directory")
	}
	return nil
}

// Called under PolicyControl. An intent written before the control commit is
// reconciled only by the same explicit answer; it grants no permission itself.
func retainAnswer(w *tasks.Workflow, q Question, a Answer) (string, error) {
	if err := validateAnswer(q, a); err != nil {
		return "", err
	}
	original := answerOriginal{Version: 1, Scope: value.MustDigest(q.Scope), Answer: a}
	encoded, err := value.Canonical(original)
	if err != nil || len(encoded)+1 > MaxAnswerBytes {
		return "", errors.New("original answer exceeds encoded evidence bound")
	}
	if err := checkAnswerDirectory(w, true); err != nil {
		return "", err
	}
	path := answerPath(w, q)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err = storage.Atomic(path, append(encoded, '\n')); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	actual, err := readAnswerOriginal(w, q)
	if err != nil {
		return "", err
	}
	if !value.Equal(actual, original) {
		return "", errors.New("original user answer differs; retain evidence for reconciliation")
	}
	return value.MustDigest(actual), nil
}

func readAnswerOriginal(w *tasks.Workflow, q Question) (answerOriginal, error) {
	var original answerOriginal
	if err := checkAnswerDirectory(w, false); err != nil {
		return original, err
	}
	b, _, err := storage.ReadRegular(answerPath(w, q), MaxAnswerBytes)
	if err != nil {
		return original, err
	}
	raw, err := value.Object(b)
	if err == nil {
		err = Decode(raw, &original)
	}
	if err != nil || original.Version != 1 || original.Scope != value.MustDigest(q.Scope) || validateAnswer(q, original.Answer) != nil {
		return original, errors.New("missing, damaged or unsupported original user answer")
	}
	return original, nil
}

func loadRetained(w *tasks.Workflow, m value.Map) (*State, error) {
	s, err := Load(m)
	if err != nil {
		return nil, err
	}
	for _, q := range s.Questions {
		if err := validateQuestionOriginal(w, q); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func validateQuestionOriginal(w *tasks.Workflow, q Question) error {
	if q.AnswerOriginal == "" {
		return nil // compatible legacy originals remain in the original question
	}
	if w == nil {
		return errors.New("original user answer authority unavailable")
	}
	original, err := readAnswerOriginal(w, q)
	if err != nil || value.MustDigest(original) != q.AnswerOriginal || !value.Equal(original.Answer, q.Answer) {
		return errors.New("original user answer unavailable or differs from accepted reference")
	}
	return nil
}

// InspectReports requires state already validated by ReadReportState/Load. It
// marks unavailable answer originals per question; it does not validate routing
// or history itself. Known disjoint original loss is not a whole-workflow stop.
// Actual consumers still validate their selected original.
func InspectReports(w *tasks.Workflow, s *State) []DecisionReport {
	reports := s.Reports()
	for i := range reports {
		if err := validateQuestionOriginal(w, s.Questions[reports[i].Question]); err != nil {
			reports[i].State, reports[i].EvidenceError = "evidence-unavailable", err.Error()
			reports[i].Options = []string{"Restore the exact retained original from authoritative evidence; summaries and retry flags cannot replace it.", "Continue known disjoint eligible work or cancel the workflow."}
		}
	}
	return reports
}

// ReadReportState validates the complete retained routing and question digests.
// Report callers mark original availability separately per question; this view
// cannot authorize any effect or replace selected-original consumption checks.
func ReadReportState(ctx context.Context, w *tasks.Workflow, immediate bool) (*State, error) {
	inspect := w.InspectPolicies
	if immediate {
		inspect = w.TryInspectPolicies
	}
	var s *State
	err := inspect(ctx, func(m value.Map) error { var err error; s, err = Load(m); return err })
	return s, err
}

// QuestionHistory is fixed-size consistency evidence for the whole version1
// question set, including the initial empty set. It is not tamper resistance
// against coordinated replacement of every state field.
type QuestionHistory struct {
	Version int    `json:"version"`
	Count   int    `json:"count"`
	Digest  string `json:"digest"`
}

func saveState(m value.Map, s *State) {
	if s.Version == 1 {
		s.QuestionAuthority = map[string]string{}
		for id, q := range s.Questions {
			s.QuestionAuthority[id] = value.MustDigest(q)
		}
		s.QuestionHistory = &QuestionHistory{Version: 1, Count: len(s.Questions), Digest: value.MustDigest(s.QuestionAuthority)}
	}
	record := value.Obj(value.Clone(s))
	if s.Version == 0 {
		// Base controls omitted this later field. Preserve that representation;
		// version1 must retain an explicit map even for the initial empty set.
		if _, present := value.Obj(m["go_decision_policies"])["question_authority"]; !present {
			delete(record, "question_authority")
		}
	}
	m["go_decision_policies"] = record
}

// Recheck structural facts under the same admission lock before retaining an
// action answer. Assignment/knowledge freshness is rechecked by the actual
// controller consumption boundary; a recorded answer cannot skip that boundary.
func (r Resolver) currentQuestionScope(b Binding, c Context, legacy bool) error {
	if r.Directory == "" {
		return nil // non-filesystem gates still require current governing authority
	}
	if expected, exists := r.resourcePins[b.Policy.ID]; exists {
		current, err := r.resourceObservation(r.resourceCallContext(), b)
		if err != nil {
			return err
		}
		if !value.Equal(expected, current) {
			return errors.New("accepted policy selector resource routes changed before answer; needs-refresh")
		}
	} else {
		// A selector can become available after initial pinning. Recheck its
		// paths and kinds using the same association as CheckAction. The saved
		// task and mode are policy labels, not the original invocation.
		b.Policy.Scope.Tasks = nil
		c.Mode = ""
		if relevant, err := actionRelevant(r, b, c); err != nil {
			return err
		} else if !relevant {
			return errors.New("policy no longer covers the proposed action; needs-refresh")
		}
	}
	if c.ObservedSources == nil {
		if legacy {
			// The exact retained v0 question predates local observations. Do
			// not invent historical facts. Current producer/consumed evidence
			// and remote conditional checks still precede actual consumption.
			return r.checkLegacyApplySources(c)
		}
		if c.Effects == nil && c.Paths == nil {
			// Unknown source plans retain their existing restrictive gate. An
			// answer cannot make an unknown apply plan executable.
			return nil
		}
		return errors.New("action question lacks observed source authority; current proposal must be checked again")
	}
	current, err := r.observeActionSources(c)
	if err != nil {
		return err
	}
	if !value.Equal(current, c.ObservedSources) {
		return errors.New("proposed action source changed before answer; current scope requires a renewed question")
	}
	return nil
}
