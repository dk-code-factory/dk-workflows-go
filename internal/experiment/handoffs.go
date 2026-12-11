package experiment

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func handoffValues(outcomes []workflow.Outcome) []any {
	values := make([]any, 0, len(outcomes))
	for _, out := range outcomes {
		values = append(values, value.Map{"id": out.ID, "complete": out.Complete, "report": out.Report, "evidence": out.Evidence, "error": out.Error})
	}
	return values
}

// boundedDependencies is deliberately restricted to this experiment's fixed
// four-stage contract. It never projects fields out of a retained report and
// falls back to the full history when the verifier did not make its candidate
// coverage explicit. Custom workflow tasks retain the engine's default history.
func boundedDependencies(next workflow.Request, prior []workflow.Outcome) ([]workflow.Outcome, error) {
	if next.ID != "experiment/2" && next.ID != "experiment/3" {
		return prior, nil
	}
	want := 2
	if next.ID == "experiment/3" {
		want = 3
	}
	if len(prior) != want || prior[0].ID != "experiment/0" || prior[1].ID != "experiment/1" || !verificationCoversReview(prior[0], prior[1]) {
		return prior, nil
	}
	if want == 3 && (prior[2].ID != "experiment/2" || !prior[2].Complete || prior[2].Error != "") {
		return prior, nil
	}
	return prior[1:], nil
}

func verificationCoversReview(review, verification workflow.Outcome) bool {
	if !review.Complete || !verification.Complete || review.Error != "" || verification.Error != "" {
		return false
	}
	if !value.Bool(review.Report["complete"]) || !value.Bool(verification.Report["complete"]) {
		return false
	}
	// Extra review fields may carry information outside this bounded contract.
	// Keep those reports intact in the handoff instead of guessing relevance.
	for key := range review.Report {
		switch key {
		case "complete", "findings", "evidence", "summary":
		default:
			return false
		}
	}
	candidates, ok := review.Report["findings"].([]any)
	if !ok {
		return false
	}
	confirmed, ok := verification.Report["findings"].([]any)
	if !ok {
		return false
	}
	statuses := map[string]string{}
	var verifications []any
	if raw, present := verification.Report["verifications"]; present {
		var ok bool
		verifications, ok = raw.([]any)
		if !ok {
			return false
		}
	}
	for _, raw := range verifications {
		entry := value.Obj(raw)
		id, disposition := value.String(entry["id"]), value.String(entry["disposition"])
		if id == "" || statuses[id] != "" || (disposition != "confirmed" && disposition != "rejected" && disposition != "unverified") {
			return false
		}
		statuses[id] = disposition
	}
	findings := map[string]bool{}
	for _, raw := range confirmed {
		entry := value.Obj(raw)
		id := value.String(entry["id"])
		if id == "" || findings[id] || value.Int(entry["line"]) <= 0 || value.String(entry["disposition"]) != "confirmed" {
			return false
		}
		for _, field := range []string{"title", "path", "severity", "reason", "scenario"} {
			if !value.Text(entry[field]) {
				return false
			}
		}
		findings[id] = true
	}
	seen := map[string]bool{}
	for _, raw := range candidates {
		candidate := value.Obj(raw)
		// Candidate extensions can carry fix constraints or source material that
		// the verifier did not repeat. Unknown nested structures also fall back;
		// the bounded finding contract uses primitive values only.
		for key, field := range candidate {
			switch key {
			case "id", "title", "path", "severity", "reason", "scenario", "disposition":
				if !value.Text(field) {
					return false
				}
			case "line":
				if value.Int(field) <= 0 {
					return false
				}
			default:
				return false
			}
		}
		id := value.String(candidate["id"])
		if id == "" || seen[id] || statuses[id] == "" || (statuses[id] == "confirmed") != findings[id] {
			return false
		}
		seen[id] = true
	}
	if len(statuses) != len(seen) {
		return false
	}
	for id := range findings {
		if !seen[id] {
			return false
		}
	}
	return true
}
