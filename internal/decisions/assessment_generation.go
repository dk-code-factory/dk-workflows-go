package decisions

import (
	"context"
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type legacyReconciliationReader interface {
	RetainedReconciliations(context.Context, Decision, string) (reports []value.Map, originalVerificationActive bool, err error)
}

func recordAssessmentGeneration(c *Catalog, previousAssessment, subject, id string) {
	if c.Coverage.AssessmentGenerations == nil {
		c.Coverage.AssessmentGenerations = map[string]string{}
	}
	c.Coverage.AssessmentGenerations[id] = value.MustDigest([]string{previousAssessment, subject})
}

func (r *Controller) recoverLegacyAssessmentGeneration(ctx context.Context, c Catalog, id string) (Catalog, error) {
	reader, ok := r.Worker.(legacyReconciliationReader)
	history := c.Decisions[id]
	if !ok || len(history) < 2 {
		return c, nil
	}
	previous, current := history[len(history)-2], history[len(history)-1]
	assessment := c.Assessments[previous.Verification]
	subject := AssessmentSubject(current)
	if current.Status != "provisional" || current.Verification != previous.Verification ||
		assessment.Decision != id || !assessment.Supported || !value.Text(assessment.Execution) ||
		assessment.Subject != AssessmentSubject(previous) || subject == assessment.Subject {
		return c, nil
	}
	reports, originalActive, err := reader.RetainedReconciliations(ctx, previous, c.Coverage.Commit)
	if err != nil {
		return c, err
	}
	for _, report := range reports {
		if value.Equal(legacyReconciledDecision(previous, report), current) {
			if originalActive {
				return c, errors.New("legacy verification claim still active; preserve its original recovery evidence")
			}
			return r.Store.Update(ctx, Snapshot(c), func(latest *Catalog) error {
				recordAssessmentGeneration(latest, previous.Verification, subject, id)
				return nil
			})
		}
	}
	return c, nil
}

// Match exactly the revision the old reconciliation transaction wrote. In
// particular, a source change from origins or an overlay promotion cannot be
// admitted merely because an older assessment used a different proof set.
func legacyReconciledDecision(previous Decision, report value.Map) Decision {
	next := previous
	next.Revision++
	next.Status = "provisional"
	extend := func(before []string, additional any) []string {
		out := slices.Clone(before)
		for _, item := range value.List(additional) {
			id := value.String(item)
			if !contains(out, id) {
				out = append(out, id)
			}
		}
		return out
	}
	next.Sources = extend(next.Sources, report["sources"])
	next.Counterevidence = extend(next.Counterevidence, report["counterevidence"])
	if len(value.List(report["supersedes"])) > 0 {
		next.Supersedes = extend(next.Supersedes, report["supersedes"])
		next.SupersessionSource = value.String(report["supersession_source"])
		next.SupersessionQuote = value.String(report["supersession_quote"])
	}
	next.Conflicts = slices.Clone(next.Conflicts)
	for _, item := range value.List(report["questions"]) {
		q := value.Obj(item)
		if kind := value.String(q["kind"]); kind == "" || kind == "contradiction" {
			id := "q-" + value.MustDigest([]any{previous.ID, value.String(q["text"])})[:24]
			next.Conflicts = append(next.Conflicts, id)
		}
	}
	return next
}
