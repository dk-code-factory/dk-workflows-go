package ci

import (
	"errors"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var ErrReadinessChecks = errors.New("ready requires successful exact-head checks and current workflow attempts")

// ReadinessEvidence consumes a fresh exact-attempt snapshot without advancing
// the CI observer's deadlines, rerun allowances or repair ownership.
func ReadinessEvidence(snapshot value.Map, required bool) (string, error) {
	if !value.Equal(snapshot["round_version"], 1) || value.List(snapshot["required_checks"]) == nil ||
		value.List(snapshot["workflows"]) == nil || value.List(snapshot["checks"]) == nil {
		return "", errors.New("ready requires complete protected-check and CI attempt evidence")
	}
	if !required && snapshot["result"] == "no_checks" && len(value.List(snapshot["required_checks"])) == 0 &&
		len(value.List(snapshot["workflows"])) == 0 && len(value.List(snapshot["checks"])) == 0 {
		return value.MustDigest(value.Map{"head": snapshot["head"], "result": "no remote checks required"}), nil
	}
	observation := Observation{Current: value.Map{}}
	if err := observation.updateRound(value.Clone(snapshot).(value.Map)); err != nil {
		return "", err
	}
	if value.Obj(observation.Current["round"])["successful"] != true {
		return "", ErrReadinessChecks
	}
	evidence := value.Map{"head": snapshot["head"]}
	for _, key := range []string{"checks", "required_checks", "workflows"} {
		digests := []string{}
		for _, row := range value.List(snapshot[key]) {
			digests = append(digests, value.MustDigest(row))
		}
		sort.Strings(digests)
		evidence[key] = digests
	}
	return value.MustDigest(evidence), nil
}
