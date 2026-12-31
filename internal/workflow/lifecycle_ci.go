package workflow

import (
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Previously successful checks cannot silently disappear from a later snapshot.
// Their identities come from immutable originals, not a new settings snapshot.
func (e *Engine) priorCIChecks(row value.Map) (map[string]bool, error) {
	expected := map[string]bool{}
	references := append([]any{row}, value.List(row["attempts"])...)
	for _, raw := range references {
		prior := value.Obj(raw)
		if prior["state"] != "succeeded" {
			continue
		}
		original, err := e.Lifecycle.Outcome(prior)
		if err != nil {
			return nil, err
		}
		var out Outcome
		if err = decodeOutcome(original, &out); err != nil {
			return nil, err
		}
		checks := value.List(value.Obj(out.Report["ci"])["checks"])
		if !outcomeSatisfied(out) || len(checks) == 0 {
			return nil, errors.New("damaged successful CI observation")
		}
		for _, raw := range checks {
			if value.Obj(out.Report["ci"])["result"] == "accepted_exceptions" && value.Obj(raw)["bucket"] == "fail" {
				continue
			}
			identity, err := ci.CheckIdentity(value.Obj(raw))
			if err != nil {
				return nil, err
			}
			expected[identity] = true
		}
	}
	return expected, nil
}
func requireCurrentCIChecks(out Outcome, expected map[string]bool) error {
	current := map[string]bool{}
	for _, raw := range value.List(value.Obj(out.Report["ci"])["checks"]) {
		check := value.Obj(raw)
		identity, err := ci.CheckIdentity(check)
		if err != nil {
			return err
		}
		if check["bucket"] == "pass" {
			current[identity] = true
			// A simple observation may later be enriched with Actions metadata.
			// Only the original, less specific obligation may use this alias.
			if check["workflow"] != nil {
				simple, err := ci.CheckIdentity(value.Merge(check, value.Map{"workflow": nil}))
				if err != nil {
					return err
				}
				current[simple] = true
			}
		}
	}
	for identity := range expected {
		if !current[identity] {
			return fmt.Errorf("previously successful CI check is missing or not successful: %s", identity)
		}
	}
	return nil
}
