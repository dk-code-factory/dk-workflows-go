package tasks

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Legacy responses are semantic evidence only. They never replace a managed
// completion receipt or establish that an SDK assignment actually ran.
type taskChecks struct {
	gate, primary   value.Map
	reports         []value.Map
	prior, findings []any
}

func taskReport(contract, report value.Map) error {
	if _, ok := report["findings"]; ok && value.List(report["findings"]) == nil {
		return errors.New("invalid checklist findings")
	}
	expected := map[string]bool{}
	for _, raw := range value.List(contract["items"]) {
		expected[value.String(value.Obj(raw)["id"])] = true
	}
	complete := true
	for _, raw := range value.List(report["checklist"]) {
		item := value.Obj(raw)
		id := value.String(item["id"])
		if !expected[id] {
			return errors.New("duplicate or unknown checklist outcome")
		}
		delete(expected, id)
		switch item["status"] {
		case "completed":
			refs := value.List(item["evidence"])
			if len(refs) == 0 {
				return errors.New("completed item requires evidence")
			}
			for _, ref := range refs {
				if !value.Text(ref) {
					return errors.New("invalid checklist reference")
				}
			}
		case "unfinished":
			complete = false
			if !value.Text(item["reason"]) {
				return errors.New("unfinished checklist item requires reason")
			}
		default:
			return errors.New("unsupported checklist status")
		}
	}
	if len(expected) != 0 || report["complete"] != complete {
		return errors.New("checklist must cover every item and agree with completion")
	}
	return nil
}

func (s *Store) taskResponse(ref value.Map) (value.Map, error) {
	hash := value.String(ref["hash"])
	if !workflowHash.MatchString(hash) || ref["file"] != hash+".json" {
		return nil, errors.New("invalid checklist reference")
	}
	path := filepath.Join(s.Root, "results", hash+".json")
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errors.New("missing or redirected checklist evidence")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("missing original checklist response")
	}
	row, err := storage.Read(path)
	if err != nil {
		return nil, err
	}
	original, err := base64.StdEncoding.Strict().DecodeString(value.String(row["original"]))
	report := value.Obj(row["report"])
	if err != nil || !value.Text(string(original)) || len(row) != 2 || report == nil || value.MustDigest(row) != hash {
		return nil, errors.New("damaged original checklist response")
	}
	if _, ok := report["findings"]; ok && value.List(report["findings"]) == nil {
		return nil, errors.New("invalid supplemental findings")
	}
	return report, nil
}

func (s *Store) taskChecks(entry, saved value.Map) (taskChecks, error) {
	gate := value.Obj(entry["checklist"])
	result := taskChecks{gate: gate, primary: saved, findings: []any{}}
	contract := value.Obj(gate["contract"])
	rounds := value.List(gate["rounds"])
	max := value.Int(contract["max_checks"])
	if err := validateTaskContract(contract); err != nil {
		return result, err
	}
	if err := checkManagedDefinition(entry, value.Obj(entry["components"]), contract); err != nil {
		return result, err
	}
	attempts := value.List(entry["attempts"])
	if len(attempts) == 0 {
		return result, errors.New("missing checklist attempt history")
	}
	last := value.Obj(attempts[len(attempts)-1])
	if last["id"] != saved["claim"] || last["status"] != "complete" || last["result"] != value.Obj(entry["result"])["file"] || last["fingerprint"] != saved["fingerprint"] {
		return result, errors.New("checklist requires its original completed attempt")
	}
	if entry["go_completion"] != nil || entry["claim"] != nil || entry["invalidated"] != nil || saved["status"] != "complete" || !value.Text(saved["claim"]) || saved["fingerprint"] != gate["fingerprint"] || gate["result"] != value.Obj(entry["result"])["hash"] || value.MustDigest(entry["components"]) != saved["fingerprint"] || rounds == nil || len(rounds) > max {
		return result, errors.New("checklist does not match completed task")
	}
	if problem := s.savedNativeDiagnostic(Capture{Components: value.Obj(entry["components"])}, saved); problem != nil {
		return result, nativeProblem(errors.New("checklist lacks valid native execution evidence"), problem)
	}
	seen, refs := map[string]bool{}, map[string]bool{}
	collect := func(report, ref value.Map) {
		findings := value.List(report["findings"])
		if len(findings) > 0 && ref != nil && !refs[value.String(ref["hash"])] {
			result.prior = append(result.prior, ref)
			refs[value.String(ref["hash"])] = true
		}
		for _, f := range findings {
			key := value.MustDigest(f)
			if !seen[key] {
				result.findings = append(result.findings, f)
				seen[key] = true
			}
		}
	}
	primary := value.Obj(saved["normalized"])
	collect(primary, nil)
	if raw, ok := gate["prior_findings"]; ok && value.List(raw) == nil {
		return result, errors.New("invalid earlier checklist evidence")
	}
	for _, raw := range value.List(gate["prior_findings"]) {
		ref := value.Obj(raw)
		report, err := s.taskResponse(ref)
		if err != nil {
			return result, err
		}
		collect(report, ref)
	}
	ids := map[string]bool{}
	for i, raw := range rounds {
		round := value.Obj(raw)
		id := value.String(round["id"])
		if !workflowID.MatchString(id) || ids[id] {
			return result, errors.New("invalid checklist round identity")
		}
		ids[id] = true
		if _, ok := round["response"]; !ok && i == len(rounds)-1 {
			break
		}
		ref := value.Obj(round["response"])
		report, err := s.taskResponse(ref)
		if err != nil {
			return result, err
		}
		if err = taskReport(contract, report); err != nil {
			return result, err
		}
		if report["complete"] == true && i != len(rounds)-1 {
			return result, errors.New("extra round after checklist completion")
		}
		result.reports = append(result.reports, report)
		collect(report, ref)
	}
	var expected any
	if len(rounds) == 0 {
		if err := taskReport(contract, primary); err != nil {
			return result, err
		}
		expected = "complete"
	} else if len(result.reports) == len(rounds) {
		if result.reports[len(rounds)-1]["complete"] == true {
			expected = "complete"
		} else if len(rounds) == max {
			expected = "failed"
			if contract["required"] == false {
				expected = "best_effort"
			}
		} else {
			return result, errors.New("missing next checklist round")
		}
	}
	if outcome, present := gate["outcome"]; !present || outcome != expected {
		return result, errors.New("checklist outcome disagrees with evidence")
	}
	return result, nil
}

func (s *Store) checkReply(entry value.Map, state taskChecks, index int) value.Map {
	gate := state.gate
	contract := value.Obj(gate["contract"])
	rounds := value.List(gate["rounds"])
	result := value.Map{"key": entry["key"], "result": filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"])), "checklist_complete": false}
	recheck := len(rounds) > 0 && index >= len(state.reports)
	if len(rounds) > 0 && !recheck && state.reports[index]["complete"] != true && index+1 < value.Int(contract["max_checks"]) {
		index++
		recheck = true
	}
	if recheck {
		return value.Merge(result, value.Map{"action": "recheck", "prompt": "Verify every item against the original assignment and evidence. Finish missing work within permission. Report each item as completed with evidence references or unfinished with a reason. Preserve the primary analysis and native observations.", "status": "checking", "claim": state.primary["claim"], "round": value.Obj(rounds[index])["id"], "check_number": index + 1, "checklist": contract})
	}
	omissions := []any{}
	if len(rounds) > 0 {
		for _, item := range value.List(state.reports[index]["checklist"]) {
			if value.Obj(item)["status"] == "unfinished" {
				omissions = append(omissions, item)
			}
		}
	}
	action := "complete"
	if len(omissions) > 0 && contract["required"] == true {
		action = "failed"
	}
	return value.Merge(result, value.Map{"action": action, "status": action, "omissions": omissions, "checklist_complete": len(omissions) == 0})
}

func (s *Store) SubmitChecklist(ctx context.Context, c Capture, claim, round string, original []byte, report value.Map) (value.Map, error) {
	if !value.Text(string(original)) || !value.Equal(c.Subject, s.Subject) || c.Checklist != nil {
		return nil, errors.New("original task checklist response required")
	}
	var reply value.Map
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		if err := s.checkGoverning(ctx, value.Obj(entry["managed"]), c); err != nil {
			return err
		}
		saved, err := s.Saved(entry)
		if err != nil {
			return err
		}
		if _, err := s.validateReassessment(entry, c); err != nil {
			return err
		}
		if err := verifyHook(m, entry, c); err != nil {
			return err
		}
		if err := bindManagedChecklist(entry, &c); err != nil {
			return err
		}
		state, err := s.taskChecks(entry, saved)
		if err != nil {
			return err
		}
		gate := state.gate
		contract := value.Obj(gate["contract"])
		if saved["claim"] != claim || saved["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) || !value.Equal(contract, c.TaskContract) {
			return errors.New("checklist requires original claim, current inputs and exact contract")
		}
		reply, err = s.commitChecklist(entry, state, round, original, report)
		return err
	})
	return reply, err
}

func (s *Store) commitChecklist(entry value.Map, state taskChecks, round string, original []byte, report value.Map) (value.Map, error) {
	var reply value.Map
	gate, saved := state.gate, state.primary
	contract := value.Obj(gate["contract"])
	err := func() error {
		var err error
		if err = taskReport(contract, report); err != nil {
			return err
		}
		payload := value.Map{"original": base64.StdEncoding.EncodeToString(original), "report": report}
		hash := value.MustDigest(payload)
		rounds := value.List(gate["rounds"])
		for i, raw := range rounds {
			r := value.Obj(raw)
			if r["id"] != round {
				continue
			}
			if ref := value.Obj(r["response"]); ref != nil {
				if ref["hash"] != hash {
					return errors.New("different response already committed for this round")
				}
				reply = s.checkReply(entry, state, i)
				return nil
			}
			if i != len(rounds)-1 || gate["outcome"] != nil {
				return errors.New("round is not pending")
			}
			path := filepath.Join(s.Root, "results", hash+".json")
			if prior, e := storage.Read(path); e == nil {
				if !value.Equal(prior, payload) {
					return errors.New("immutable checklist evidence collision")
				}
			} else if !errors.Is(e, os.ErrNotExist) {
				return e
			} else if e = storage.Write(path, payload); e != nil {
				return e
			}
			r["response"] = value.Map{"hash": hash, "file": hash + ".json"}
			if report["complete"] == true {
				gate["outcome"] = "complete"
			} else if len(rounds) == value.Int(contract["max_checks"]) {
				gate["outcome"] = "failed"
				if contract["required"] == false {
					gate["outcome"] = "best_effort"
				}
			} else {
				gate["rounds"] = append(rounds, value.Map{"id": ID()})
			}
			state, err = s.taskChecks(entry, saved)
			if err != nil {
				return err
			}
			reply = s.checkReply(entry, state, i)
			return nil
		}
		return fmt.Errorf("unknown checklist round %q", round)
	}()
	return reply, err
}

func freshTaskGate(c Capture, result any) value.Map {
	return value.Map{"contract": value.Clone(c.TaskContract), "fingerprint": c.Fingerprint, "result": result, "outcome": nil, "rounds": []any{}}
}

// An upstream managed entry owns its definition even when the caller
// supplies only the analysis spec. Missing or changed definitions fail closed.
func bindManagedChecklist(entry value.Map, c *Capture) error {
	if entry["managed"] == nil {
		return nil
	}
	if c.Checklist != nil {
		if c.assessed != nil && entry["checklist"] == nil && value.Equal(entry["managed"], c.assessed.descriptor) && value.Equal(c.Checklist, CompletionChecklist()) && value.Equal(c.Components, entry["components"]) {
			return nil
		}
		return errors.New("managed task cannot switch checklist protocols")
	}
	if c.TaskContract == nil {
		c.TaskContract = value.Obj(value.Obj(entry["checklist"])["contract"])
	}
	return checkManagedDefinition(entry, c.Components, c.TaskContract)
}

func checkManagedDefinition(entry, components, contract value.Map) error {
	if managed := value.Obj(entry["managed"]); entry["managed"] != nil {
		expected, err := TaskChecklist(components, value.Obj(managed["definition"]))
		if value.Obj(managed["definition"]) == nil || err != nil || !value.Equal(expected, contract) {
			return errors.New("managed checklist requires its original definition")
		}
	}
	return nil
}

func (s *Store) prepareTaskChecks(entry value.Map, c Capture, o StartOptions) (value.Map, error) {
	if c.Checklist != nil || entry["go_completion"] != nil || entry["go_reviewer_phase"] != nil || o.OnceIdentity != "" || o.Refresh {
		return nil, errors.New("task checklist cannot replace managed acceptance or recovery")
	}
	if c.TaskContract == nil {
		return nil, errors.New("retained checklist needs its evidence validator; preserve original work")
	}
	if err := validateTaskContract(c.TaskContract); err != nil {
		return nil, err
	}
	gate := value.Obj(entry["checklist"])
	if entry["checklist"] != nil && gate == nil {
		return nil, errors.New("invalid retained task checklist")
	}

	if entry["invalidated"] != nil {
		attempts := value.List(entry["attempts"])
		if len(attempts) > 0 && gate == nil && entry["managed"] != nil && taskKind(value.Obj(entry["managed"])) == "task" {
			last := value.Obj(attempts[len(attempts)-1])
			marker := value.Obj(entry["invalidated"])
			if last["checklist"] != nil && marker["ordinary_attempt"] == value.MustDigest(last) && value.Text(marker["reason"]) && last["invalidation_reason"] == marker["reason"] {
				return nil, nil
			}
		}
		if len(attempts) > 0 && gate == nil && c.HookPhase != nil && taskKind(value.Obj(entry["managed"])) == "hook" {
			last := value.Obj(attempts[len(attempts)-1])
			if last["status"] == "interrupted" && last["hook_phase"] == value.MustDigest(c.HookPhase["occurrence"]) && last["checklist"] != nil && value.Text(last["recovery"]) {
				return nil, nil
			}
		}
		return nil, errors.New("invalidated task checklist requires explicit recovery")
	}
	if entry["claim"] != nil {
		if gate == nil || !value.Equal(gate["contract"], c.TaskContract) {
			return nil, errors.New("active task requires original checklist")
		}
		return nil, nil
	}
	if entry["result"] == nil {
		if gate != nil {
			return nil, errors.New("checklist lost its primary")
		}
		return nil, nil
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	if saved["status"] != "complete" {
		return nil, nil
	}
	var state taskChecks
	if gate != nil {
		state, err = s.taskChecks(entry, saved)
		if err != nil {
			return nil, err
		}
	}
	if saved["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) {
		return nil, nil
	}
	if o.Recover != "" {
		return nil, errors.New("recovery id is not active")
	}
	if gate == nil || !value.Equal(gate["contract"], c.TaskContract) {
		if o.ReuseOnly {
			return nil, ErrReuseRequired
		}
		gate = freshTaskGate(c, value.Obj(entry["result"])["hash"])
		if len(state.prior) > 0 {
			gate["prior_findings"] = state.prior
		}
		gate["rounds"] = []any{value.Map{"id": ID()}}
		entry["checklist"] = gate
		state, err = s.taskChecks(entry, saved)
		if err != nil {
			return nil, err
		}
	}
	if gate["outcome"] == nil || gate["outcome"] == "failed" {
		if o.ReuseOnly {
			return nil, ErrReuseRequired
		}
		return s.checkReply(entry, state, len(value.List(gate["rounds"]))-1), nil
	}
	return nil, nil
}

func taskSubmission(original []byte, report value.Map, status string, evidence []byte, progress any) string {
	var native any
	if evidence != nil {
		native = base64.StdEncoding.EncodeToString(evidence)
	}
	return value.MustDigest(value.Map{"original": base64.StdEncoding.EncodeToString(original), "report": report, "status": status, "native": native, "progress": progress})
}
