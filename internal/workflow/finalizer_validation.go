package workflow

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// These checks depend only on the selected contract and the returned report.
// Keep them separate from execution, durable proof lookup and publication.
func validateFinalizerVerification(report, candidate value.Map) error {
	if report["verified"] != true || report["candidate_digest"] != value.MustDigest(candidate) || !feedbackReferences(report) || fixConcerns(Outcome{Report: report}) || len(value.List(report["findings"])) > 0 {
		return errors.New("independent finalizer/answer verification incomplete")
	}
	return nil
}

func validateDescriptionFields(report, options value.Map) error {
	fields := value.Obj(report["fields"])
	if fields == nil {
		return errors.New("PR description finalizer requires actual selected fields")
	}
	for key, field := range fields {
		if key != "title" && key != "body" || options["update_"+key] != true {
			return errors.New("PR description proposed a disabled field")
		}
		if text, ok := field.(string); !ok || key == "title" && (!value.Text(text) || strings.ContainsAny(text, "\r\n")) {
			return errors.New("invalid proposed PR description field")
		}
	}
	for _, key := range []string{"title", "body"} {
		if _, present := fields[key]; options["update_"+key] == true && !present {
			return errors.New("selected PR description field missing")
		}
	}
	return nil
}

func validateControllerFinalizer(skill string, work Outcome) error {
	switch skill {
	case config.ValidationSkill:
		if value.Obj(work.Report["validation"])["inputs_current"] != true {
			return errors.New("required validation finalizer lacks current execution proof")
		}
	case "dk-workflows:dk-ci":
		if work.LiveCheck != "ci" {
			return errors.New("required CI finalizer lacks current controller proof")
		}
	case prDecisionSkill:
		if !value.Text(work.Report["decision_snapshot"]) || value.List(work.Report["pr_decisions"]) == nil || len(value.List(work.Report["decision_receipts"])) == 0 || value.List(work.Report["open_questions"]) == nil || len(value.List(work.Report["open_questions"])) > 0 {
			return errors.New("PR decision finalizer lacks settled evidence")
		}
	default:
		return fmt.Errorf("selected %s has no verified finalizer completion contract", skill)
	}
	return nil
}
