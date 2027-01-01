package workflow

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The bundled verification occurrence is instruction-only. Never infer this
// responsibility from a substring of a user-provided prompt.
const incomingVerification = "Return independent verification dispositions under the governing output and native evidence contracts. Do not edit, publish or recursively invoke the review workflow."

func verificationSlot(parent Request, call config.Invocation) bool {
	return parent.Invocation.Skill == "dk-workflows:dk-pr-review" && call.Skill == "" && call.Instructions == incomingVerification
}

func incomingDispositions(report value.Map, candidates []any) (map[string]bool, error) {
	rows, ok := report["dispositions"].([]any)
	findings, explicit := report["findings"].([]any)
	if !ok || len(rows) != len(candidates) || !explicit || len(findings) != 0 || report["complete"] != true || fixConcerns(Outcome{Report: report}) {
		return nil, errors.New("independent verification requires complete dispositions without new findings or concerns")
	}
	if raw, present := report["blockers"]; present {
		if blockers, ok := raw.([]any); !ok || len(blockers) != 0 {
			return nil, errors.New("blocked independent verification")
		}
	}
	pending := map[string]bool{}
	for _, raw := range candidates {
		id := value.String(value.Obj(raw)["id"])
		if id == "" || pending[id] {
			return nil, errors.New("ambiguous review candidate identity")
		}
		pending[id] = true
	}
	rejected := map[string]bool{}
	for _, raw := range rows {
		row := value.Obj(raw)
		id := value.String(row["id"])
		if !pending[id] || !value.Text(row["reason"]) || !value.Text(row["severity"]) || len(value.List(row["references"])) == 0 {
			return nil, errors.New("unknown, duplicate or unsupported finding disposition")
		}
		delete(pending, id)
		for _, ref := range value.List(row["references"]) {
			if !value.Text(ref) {
				return nil, errors.New("missing finding evidence")
			}
		}
		switch row["status"] {
		case "rejected":
			rejected[id] = true
		case "uncertain": // Remains an unresolved candidate. Never eligible for posting.
		case "confirmed":
			path := value.String(row["path"])
			line := value.Int(row["line"])
			if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\x00\r\n") || line < 1 || !value.Equal(line, row["line"]) {
				return nil, errors.New("confirmed finding requires a changed-line location")
			}
		default:
			return nil, errors.New("unknown finding disposition")
		}
	}
	return rejected, nil
}

// Only the engine constructs this assignment, using all prior results even
// when a caller narrows task dependencies. A candidate-free pass costs no leaf.
func (e *Engine) verifyIncoming(ctx context.Context, parent, child Request, prior []Outcome, ancestors []string) (Outcome, map[string]string, error) {
	var covered bool
	for _, out := range prior {
		if out.configuredReview && currentFixReview(out) {
			covered = true
		}
		if !outcomeSatisfied(out) && !out.Optional {
			return Outcome{}, nil, errors.New("required review discovery incomplete")
		}
	}
	if !covered || child.requiredReviewMissing {
		return Outcome{}, nil, errors.New("verification requires current ordinary reviewer coverage")
	}
	candidates := fixFindings(aggregate(parent.ID, prior))
	if len(candidates) == 0 {
		if err := cleanIncomingReview(prior); err != nil {
			return Outcome{}, nil, err
		}
		return Outcome{ID: child.ID, Complete: true, Report: value.Map{"complete": true, "findings": []any{}, "verification": "not_applicable", "discovery": value.MustDigest(dependencyOutcomes(prior))}}, nil, nil
	}
	behavior, err := e.Config.Behavior(parent.Invocation.Skill, "finding-verification", e.Repository, e.Upstream, parent.Invocation.Behavior, parent.Invocation.Options)
	if err != nil {
		return Outcome{}, nil, err
	}
	child.Invocation.Instructions = behavior.Prompt + "\n\n" + child.Invocation.Instructions + " Return complete, findings: [], and dispositions for every review_context candidate with id, status (confirmed, rejected or uncertain), reason, severity, references (nonempty source strings), and for confirmed findings path and positive integer line. Preserve disagreements in reasons."
	reviewContext := value.Map{"candidates": candidates, "behavior": behavior.Fingerprint}
	inspection, err := e.incomingInspection(ctx, parent, prior)
	if err != nil {
		return Outcome{}, nil, err
	}
	if inspection != nil {
		reviewContext["followups"] = inspection
		child.Invocation.Instructions += followupInstructions + " For every confirmed finding supply a boolean blocking. For new confirmed findings supply publicComment with a concrete user-facing explanation, evidence and correction. Keep internal verification notes, private sources, costs, limitations and coverage out of public text. Supply publicSummary with substantive repository findings when applicable."
	}
	var checks value.Map
	if g, ok := servicepolicy.Bound(ctx); ok && g.Incoming() {
		checks, err = e.checkCandidates(ctx, child, reviewContext, ancestors)
		if err != nil {
			return Outcome{}, nil, err
		}
		reviewContext["independent_checks"] = checks
		child.Invocation.Instructions += " Reconcile the independent checks. Report any disagreements explicitly. Conflicting statuses or locations block publication."
	}
	child.Checklist = tasks.CompletionChecklist()
	child = child.withControllerEvidence("previous", dependencyOutcomes(prior)).withControllerEvidence("review_context", reviewContext)
	child.Validate = func(report value.Map) error { _, err := incomingDispositions(report, candidates); return err }
	out, err := e.execute(ctx, child, ancestors)
	out.currentReview = false
	if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
		return out, nil, errors.Join(err, errors.New("independent verification lacks accepted native evidence"))
	}
	for _, raw := range candidates {
		candidate := value.Obj(raw)
		if value.Equal(candidate["native"], out.NativeEvidence) || out.Evidence != "" && candidate["evidence"] == out.Evidence {
			return out, nil, errors.New("verification cannot reuse the discovery invocation")
		}
	}
	rejected, err := incomingDispositions(out.Report, candidates)
	if err != nil {
		return out, nil, err
	}
	if err := e.confirmChecks(ctx, checks, out.Report); err != nil {
		return out, nil, err
	}
	followups, err := e.assessFollowups(ctx, parent, inspection, out.Report)
	if err != nil {
		return out, nil, err
	}
	out.incomingProof = &incomingProof{inspection: inspection, verifier: child, followups: followups, receipt: value.MustDigest(out.NativeEvidence), dispositions: value.Map{}}
	for _, raw := range value.List(out.Report["dispositions"]) {
		row := value.Obj(raw)
		out.incomingProof.dispositions[value.String(row["id"])] = row
	}
	proofs := map[string]string{}
	for id := range rejected {
		proofs[id] = value.MustDigest(out.NativeEvidence)
	}
	return out, proofs, nil
}
