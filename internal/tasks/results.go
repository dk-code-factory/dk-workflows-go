package tasks

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (s *Store) Result(key, section string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	result := value.Map{"key": key, "status": saved["status"], "result": path}
	switch section {
	case "original":
		raw, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil {
			return nil, err
		}
		result[section] = strings.ToValidUTF8(string(raw), "\uFFFD")
	case "checklist":
		if entry["checklist"] == nil {
			return value.Map{"key": key, "checklist": entry["go_completion"]}, nil
		}
		state, err := s.taskChecks(entry, saved)
		if err != nil {
			return nil, err
		}
		gate := state.gate
		if len(state.reports) > 0 {
			gate["latest_report"] = state.reports[len(state.reports)-1]
		} else if gate["outcome"] == "complete" {
			gate["latest_report"] = saved["normalized"]
		}
		return value.Map{"key": key, "checklist": gate}, nil
	case "normalized", "findings":
		report, err := s.reportFromEntry(entry, saved)
		if err != nil {
			return nil, err
		}
		sources := []any{path}
		if entry["checklist"] != nil || len(value.List(value.Obj(entry["go_completion"])["checks"])) > 0 {
			for _, raw := range value.List(report["completion_evidence"]) {
				ref := value.Obj(raw)
				sources = append(sources, filepath.Join(s.Root, "results", value.String(ref["file"])))
			}
		}
		result["sources"] = sources
		if _, ok := report["findings"]; !ok {
			report["findings"] = []any{}
		}
		result[section] = report
		if section == "findings" {
			result[section] = report["findings"]
		}
	default:
		return nil, errors.New("unknown task result section")
	}
	return result, nil
}

// A linked PR owns its progress events locally. Only counters and grants
// belong to the original repository ledger.
func (s *Store) progressState(m value.Map, run string) (value.Map, error) {
	if !value.Text(run) {
		return nil, errors.New("progress requires a retained run")
	}
	owner, id, err := s.developmentBudgetOwner(m)
	if err != nil {
		return nil, err
	}
	if owner != nil {
		if run != id {
			return nil, errors.New("progress requires original development run")
		}
		if _, err = s.readDevelopmentBudget(owner, id); err != nil {
			return nil, err
		}
		if _, ok := m["go_linked_progress"]; !ok {
			m["go_linked_progress"] = value.Map{"progress": []any{}}
		}
		return value.Obj(m["go_linked_progress"]), nil
	}
	state := value.Obj(value.Obj(m["runs"])[run])
	if state == nil {
		return nil, errors.New("unknown retained progress run")
	}
	return state, nil
}
func (s *Store) appendProgress(m, claim value.Map, progress any) error {
	state, err := s.progressState(m, value.String(claim["run"]))
	if err != nil {
		return err
	}
	records := value.List(state["progress"])
	if records == nil {
		return errors.New("damaged task progress")
	}
	state["progress"] = append(records, value.Map{"claim": claim["id"], "value": progress})
	return nil
}
func (s *Store) Progress(run string, after, limit int) (value.Map, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("progress requires a nonnegative offset and limit from 1 to 100")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	state, err := s.progressState(m, run)
	if err != nil {
		return nil, err
	}
	records := value.List(state["progress"])
	if records == nil {
		return nil, errors.New("damaged task progress")
	}
	begin := min(after, len(records))
	end := begin + min(limit, len(records)-begin)
	var next any
	if end < len(records) {
		next = end
	}
	return value.Map{"run": run, "records": records[begin:end], "next": next, "total": len(records)}, nil
}

// ActiveBinding returns requirements for a specific active claim. It creates
// no observations and cannot establish execution.
func (s *Store) ActiveBinding(c Capture, claimID string) (value.Map, error) {
	if !value.Equal(s.Subject, c.Subject) {
		return nil, errors.New("different task subject")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	claim := value.Obj(entry["claim"])
	if !value.Text(claimID) || claim["id"] != claimID || claim["fingerprint"] != c.Fingerprint || !value.Equal(entry["components"], c.Components) {
		return nil, errors.New("native binding requires the original active claim and unchanged inputs")
	}
	if err := verifyHook(m, entry, c); err != nil {
		return nil, err
	}
	if _, err := s.validateReassessment(entry, c); err != nil {
		return nil, err
	}
	binding, err := NativeBinding(c.Components, claim)
	if err != nil {
		return nil, err
	}
	return value.Map{"binding": binding, "requirements": c.Components["native_review"]}, nil
}

// Status is a read-only index. Assignment freshness requires a separate
// live capture. A linked PR exposes only its own run from the owner.
func (s *Store) Status(run string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	return s.statusFromManifest(m, run, false)
}
func (s *Store) statusFromManifest(m value.Map, run string, resume bool) (value.Map, error) {
	runs, err := s.budgetRuns(m)
	if err != nil {
		return nil, err
	}
	owner, id, err := s.developmentBudgetOwner(m)
	if err != nil {
		return nil, err
	}
	summaries := value.Map{}
	for name, raw := range runs {
		if run != "" && name != run || owner != nil && name != id {
			continue
		}
		state := value.Obj(raw)
		budget, err := ReviewBudget(state)
		if err != nil {
			return nil, err
		}
		cycles := value.List(state["cycles"])
		var latest any
		if len(cycles) > 0 {
			latest = cycles[len(cycles)-1]
		}
		summary := value.Clone(state).(value.Map)
		delete(summary, "progress")
		if owner != nil {
			state = value.Obj(m["go_linked_progress"])
		}
		parts := []string{"runs", name, "progress"}
		if owner != nil {
			parts = []string{"go_linked_progress", "progress"}
		}
		summary["progress_ref"] = value.Map{"manifest": s.Manifest(), "pointer": taskPointer(parts)}
		summary["review_budget"], summary["cycle"], summary["progress_count"] = budget, latest, len(value.List(state["progress"]))
		summaries[name] = summary
	}
	if run != "" && summaries[run] == nil {
		return nil, errors.New("unknown task run")
	}
	entries := value.Obj(m["entries"])
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows, active := []any{}, []any{}
	for _, key := range keys {
		entry := value.Obj(entries[key])
		attempts := value.List(entry["attempts"])
		if claim := entry["claim"]; claim != nil {
			active = append(active, claim)
		}
		if run != "" && resume {
			// Ordinary evidence is reusable across runs. Occurrences belong
			// only to their retained workflow, even if no attempt was charged.
			managed := value.Obj(entry["managed"])
			if occurrenceTask(managed) && managed["run"] != run {
				continue
			}
		} else if run != "" {
			matched := false
			for _, attempt := range attempts {
				if value.Obj(attempt)["run"] == run {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		row := value.Map{"key": key, "task": value.Obj(value.Obj(entry["components"])["task"])["id"], "attempts": len(attempts), "unfinished": entry["claim"], "result": entry["result"], "managed": entry["managed"] != nil}
		if len(attempts) > 0 {
			row["status"] = value.Obj(attempts[len(attempts)-1])["status"]
		}
		rows = append(rows, row)
	}
	phases := []any{}
	for key, raw := range value.Obj(m["hook_phases"]) {
		occurrence := value.Obj(value.Obj(raw)["occurrence"])
		if run == "" || occurrence["run"] == run {
			phases = append(phases, value.Map{"key": key, "snapshot": value.MustDigest(raw), "occurrence": occurrence})
		}
	}
	sort.Slice(phases, func(i, j int) bool {
		return value.String(value.Obj(phases[i])["key"]) < value.String(value.Obj(phases[j])["key"])
	})
	return value.Map{"contract": Contract, "manifest": s.Manifest(), "subject": s.Subject, "tasks": rows, "unfinished": active, "runs": summaries, "hook_phases": phases}, nil
}
