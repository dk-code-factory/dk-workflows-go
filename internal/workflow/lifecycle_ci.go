package workflow

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func ciCheckIdentity(check value.Map) (string, error) {
	name := value.String(check["name"])
	if name == "" {
		return "", errors.New("CI check identity missing")
	}
	kind := "check:"
	if check["status_id"] != nil {
		kind = "status:"
	}
	return kind + name, nil
}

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
		if err = json.Unmarshal(original, &out); err != nil {
			return nil, err
		}
		checks := value.List(value.Obj(out.Report["ci"])["checks"])
		if !outcomeSatisfied(out) || len(checks) == 0 {
			return nil, errors.New("damaged successful CI observation")
		}
		for _, raw := range checks {
			identity, err := ciCheckIdentity(value.Obj(raw))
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
		identity, err := ciCheckIdentity(check)
		if err != nil {
			return err
		}
		if check["bucket"] == "pass" {
			current[identity] = true
		}
	}
	for identity := range expected {
		if !current[identity] {
			return fmt.Errorf("previously successful CI check is missing or not successful: %s", identity)
		}
	}
	return nil
}
