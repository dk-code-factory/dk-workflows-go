package ci

import (
	"errors"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var ErrReadinessChecks = errors.New("ready requires successful exact-head checks and current workflow attempts")

// ReadinessEvidence consumes a fresh exact-attempt snapshot without advancing
// the CI observer's deadlines, rerun allowances or repair ownership.
func ReadinessEvidence(snapshot value.Map, required bool, accepted ...value.Map) (string, error) {
	if !value.Equal(snapshot["round_version"], 1) || value.List(snapshot["required_checks"]) == nil ||
		value.List(snapshot["workflows"]) == nil || value.List(snapshot["checks"]) == nil {
		return "", errors.New("ready requires complete protected-check and CI attempt evidence")
	}
	if err := requireReadinessObligations(snapshot, accepted); err != nil {
		return "", err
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

type readinessCheckKey struct {
	name       string
	status     bool
	app, runID int
}

func readinessCheck(check value.Map) readinessCheckKey {
	return readinessCheckKey{value.String(check["name"]), check["status_id"] != nil, value.Int(check["app_id"]), value.Int(check["run_id"])}
}

// Exact-head CI originals contribute source identity and minimum attempts. A
// local workflow's selected simple CI observation may lack Actions run IDs;
// its check still has to be present in the current exact-attempt snapshot.
func requireReadinessObligations(snapshot value.Map, accepted []value.Map) error {
	checks := map[readinessCheckKey]int{}
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		key := readinessCheck(check)
		attempt := value.Int(check["job_attempt"])
		checks[key] = max(checks[key], attempt)
		key.runID = 0
		checks[key] = max(checks[key], attempt)
	}
	runs := map[int]value.Map{}
	for _, raw := range value.List(snapshot["workflows"]) {
		run := value.Obj(raw)
		runs[value.Int(run["run_id"])] = run
	}
	for _, prior := range accepted {
		if prior["head"] != snapshot["head"] {
			continue
		}
		if len(value.List(prior["checks"])) == 0 {
			return errors.New("selected successful CI has no check identities")
		}
		for _, raw := range value.List(prior["checks"]) {
			observed := value.Obj(raw)
			attempt, present := checks[readinessCheck(observed)]
			if !present || attempt < value.Int(observed["job_attempt"]) {
				return ErrReadinessChecks
			}
		}
		for _, raw := range value.List(prior["workflows"]) {
			observed := value.Obj(raw)
			latest := runs[value.Int(observed["run_id"])]
			if latest == nil || !value.Equal(latest["workflow_id"], observed["workflow_id"]) || value.Int(latest["attempt"]) < value.Int(observed["attempt"]) {
				return ErrReadinessChecks
			}
		}
	}
	return nil
}
