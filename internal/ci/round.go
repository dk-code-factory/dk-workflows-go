package ci

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ErrImplementationRound requires publication and observation of the completed
// source owner's head before a different implementation assignment can start.
var ErrImplementationRound = errors.New("previous implementation round must be published and observed before another repair assignment")

// CheckIdentity distinguishes independent check producers while allowing a
// new execution of the same job. Commit statuses are identified by context.
func CheckIdentity(check value.Map) (string, error) {
	name := value.String(check["name"])
	if name == "" {
		return "", errors.New("round check name is missing")
	}
	if check["status_id"] != nil {
		return "status:" + name, nil
	}
	return fmt.Sprintf("check:%d:%v:%s", value.Int(check["app_id"]), check["workflow"], name), nil
}

func validateRound(round value.Map) error {
	if round == nil || (!value.Equal(round["version"], 1) && !value.Equal(round["version"], 2)) || value.Obj(round["required"]) == nil || value.Obj(round["attempts"]) == nil {
		return errors.New("damaged CI round evidence; restore without resetting")
	}
	for key, required := range value.Obj(round["required"]) {
		if key == "" || required != true {
			return errors.New("damaged required CI check identity")
		}
	}
	for key, raw := range value.Obj(round["attempts"]) {
		id, err := strconv.Atoi(key)
		n, ok := number(raw)
		if err != nil || id <= 0 || !ok || n < 1 || n != float64(int(n)) {
			return errors.New("damaged retained CI run attempt")
		}
	}
	owner, ownerPresent := round["implementation_owner"]
	attempts, attemptsPresent := round["implementation_attempts"]
	if ownerPresent != attemptsPresent || ownerPresent && (!value.Text(owner) || len(value.String(attempts)) != 64 || strings.Trim(value.String(attempts), "0123456789abcdef") != "") {
		return errors.New("damaged CI implementation ownership; restore without resetting")
	}
	return nil
}

// Version 1 omitted app IDs. Recover them only from the original snapshot,
// never from the incoming poll, which may have a different producer.
func upgradeRoundKeys(round, last value.Map) error {
	required := value.Obj(round["required"])
	upgraded := value.Map{}
	for key := range required {
		if strings.HasPrefix(key, "status:") {
			upgraded[key] = true
		}
	}
	for _, raw := range value.List(last["checks"]) {
		check := value.Obj(raw)
		if check["status_id"] != nil {
			continue
		}
		old := fmt.Sprintf("check:%v:%s", check["workflow"], check["name"])
		if required[old] != true {
			continue
		}
		key, err := CheckIdentity(check)
		if err != nil {
			return err
		}
		upgraded[key] = true
		delete(required, old)
	}
	for key := range required {
		if !strings.HasPrefix(key, "status:") {
			return errors.New("missing original CI check source for retained round")
		}
	}
	round["required"], round["version"] = upgraded, 2
	return nil
}

// updateRound retains the union of observed check obligations and monotonic
// workflow attempts in the existing head window. Missing checks stay pending;
// retries and reruns never reset the window or another controller's budgets.
func (o *Observation) updateRound(result value.Map) error {
	if !value.Equal(result["round_version"], 1) {
		return errors.New("exact-attempt CI round snapshot required")
	}
	round := value.Obj(o.Current["round"])
	if round == nil {
		round = value.Map{"version": 2, "required": value.Map{}, "attempts": value.Map{}}
	} else if err := validateRound(round); err != nil {
		return err
	}
	round = value.Clone(round).(value.Map)
	if value.Equal(round["version"], 1) {
		if err := upgradeRoundKeys(round, value.Obj(o.Current["last_result"])); err != nil {
			return err
		}
	}
	current := map[string]bool{}
	pending, failed, successful := false, false, true
	for _, raw := range value.List(result["checks"]) {
		check := value.Obj(raw)
		if check["app"] == "github-actions" && value.Int(check["run_id"]) <= 0 {
			pending, successful = true, false
			continue
		}
		key, err := CheckIdentity(check)
		if err != nil || current[key] {
			return errors.Join(err, errors.New("ambiguous CI round check identity"))
		}
		current[key] = true
		value.Obj(round["required"])[key] = true
		bucket := check["bucket"]
		pending = pending || bucket == "pending"
		failed = failed || bucket == "fail"
		successful = successful && bucket == "pass"
		if bucket != "pending" && bucket != "fail" && bucket != "pass" && bucket != "cancel" && bucket != "skipping" {
			return errors.New("unsupported CI round check disposition")
		}
	}
	for key := range value.Obj(round["required"]) {
		pending = pending || !current[key]
	}
	for _, raw := range value.List(result["required_checks"]) {
		required := value.Obj(raw)
		found := false
		for _, raw := range value.List(result["checks"]) {
			check := value.Obj(raw)
			if required["name"] == check["name"] && (value.Int(required["app_id"]) == 0 || value.Equal(required["app_id"], check["app_id"])) {
				found = true
			}
		}
		pending = pending || !found
	}
	seen := map[string]bool{}
	for _, raw := range value.List(result["workflows"]) {
		run := value.Obj(raw)
		id, attempt := value.Int(run["run_id"]), value.Int(run["attempt"])
		key := strconv.Itoa(id)
		if id <= 0 || attempt <= 0 || seen[key] || attempt < value.Int(value.Obj(round["attempts"])[key]) {
			return errors.New("stale or ambiguous CI workflow attempt")
		}
		seen[key] = true
		value.Obj(round["attempts"])[key] = attempt
		pending = pending || run["status"] != "completed"
		successful = successful && run["status"] == "completed" && run["conclusion"] == "success"
	}
	for key := range value.Obj(round["attempts"]) {
		pending = pending || !seen[key]
	}
	pending = pending || result["result"] == "pending" || len(current) == 0
	round["terminal"] = !pending
	round["successful"] = !pending && successful
	round["repair_allowed"] = !pending && (successful || failed)
	o.Current["round"] = round
	checkless := result["result"] == "no_checks" && len(value.List(result["required_checks"])) == 0 &&
		len(value.Obj(round["required"])) == 0 && len(value.Obj(round["attempts"])) == 0
	if pending && !checkless {
		result["result"], result["raw_result"] = "pending", "pending"
	} else if !successful && result["result"] == "success" {
		result["result"], result["raw_result"] = "failure", "failure"
	}
	return nil
}

// RepairAllowed is a current observation result, never reusable permission.
func (o *Observation) RepairAllowed() bool {
	return value.Obj(o.Current["round"])["repair_allowed"] == true
}

// AdmitImplementation binds this published head/attempt round to one retained
// assignment. A second repair cannot reuse a previous round before publication
// and observation of another head/attempt. Retry of that same assignment retains
// its existing task allowance rather than manufacturing another round.
func (o *Observation) AdmitImplementation(owner string) error {
	if o.unlock == nil || owner == "" || !o.RepairAllowed() {
		return errors.New("current terminal CI round required for implementation")
	}
	round := value.Obj(o.Current["round"])
	if err := validateRound(round); err != nil {
		return err
	}
	attempts := value.MustDigest(round["attempts"])
	if round["implementation_attempts"] == attempts && round["implementation_owner"] != nil && round["implementation_owner"] != owner {
		return ErrImplementationRound
	}
	round["implementation_owner"], round["implementation_attempts"] = owner, attempts
	return storage.Write(o.Path, o.State)
}

// CheckImplementationOwner verifies existing ownership of the observed attempt
// for recovery of completed edits. It never admits a new implementation.
func (o *Observation) CheckImplementationOwner(owner string) error {
	if o.unlock == nil || owner == "" || !o.RepairAllowed() {
		return errors.New("current terminal CI round required for implementation recovery")
	}
	round := value.Obj(o.Current["round"])
	if err := validateRound(round); err != nil {
		return err
	}
	if round["implementation_owner"] != owner || round["implementation_attempts"] != value.MustDigest(round["attempts"]) {
		return ErrImplementationRound
	}
	return nil
}
