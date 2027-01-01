package tasks

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// BatchStatus compares fresh captures to one manifest snapshot without
// reserving claims or changing the selected run's allowances.
func (s *Store) BatchStatus(ctx context.Context, batch value.Map, run string, compact, explain bool) (value.Map, error) {
	specs := value.List(batch["specs"])
	if specs == nil {
		return nil, errors.New("task status requires specs array")
	}
	for name, raw := range batch {
		switch name {
		case "specs":
		case "tolerate_missing":
			if _, ok := raw.(bool); !ok {
				return nil, errors.New("tolerate_missing must be boolean")
			}
		default:
			return nil, errors.New("unexpected task status field")
		}
	}
	for _, raw := range specs {
		spec := value.Obj(raw)
		subject, err := specSubject(spec)
		if err != nil || !value.Equal(subject, s.Subject) {
			return nil, errors.New("task status requires the selected subject")
		}
		if _, external := spec["go_external_review"]; external {
			return nil, errors.New("external review requires managed controller")
		}
	}
	captures := make([]Capture, len(specs))
	rows := make([]any, len(specs))
	for i, raw := range specs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		spec := value.Obj(raw)
		c, err := CaptureSpec(ctx, spec)
		if err != nil {
			if batch["tolerate_missing"] != true {
				return nil, err
			}
			task, skill := value.String(value.Obj(spec["task"])["id"]), value.String(value.Obj(spec["skill"])["identity"])
			if task == "" || skill == "" {
				return nil, err
			}
			rows[i] = value.Map{"key": Key(s.Subject, task, skill, value.Obj(spec["options"])), "task": task, "reason": "refresh_required", "coverage_complete": false, "reusable": false, "diagnostic": diagnostics.Failure(err, s.Manifest())["diagnostic"]}
			continue
		}
		captures[i] = c
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	status, err := s.statusFromManifest(m, run, false)
	if err != nil {
		return nil, err
	}
	entries := value.Obj(m["entries"])
	for i, c := range captures {
		if rows[i] != nil {
			continue
		}
		entry := value.Obj(entries[c.Key])
		row := s.InspectTask(c, entry, explain)
		row["task"] = value.Obj(c.Components["task"])["id"]
		row["invalidated"] = entry["invalidated"]
		row["coverage_complete"] = row["coverage_complete"] == true || row["reusable"] == true
		if saved, e := s.Saved(entry); e == nil {
			row["completion"] = saved["status"]
		}
		changed := []any{}
		previous := value.Obj(entry["components"])
		for _, field := range slices.Sorted(maps.Keys(c.Components)) {
			if !value.Equal(previous[field], c.Components[field]) {
				changed = append(changed, field)
			}
		}
		row["changed"] = changed
		if row["reusable"] != true {
			delete(row, "findings")
		}
		if compact {
			if findings := value.List(row["findings"]); findings != nil {
				row["finding_count"] = len(findings)
			}
			delete(row, "findings")
		}
		rows[i] = row
	}
	if !compact {
		for name, raw := range value.Obj(status["runs"]) {
			state, err := s.progressState(m, name)
			if err != nil {
				return nil, err
			}
			value.Obj(raw)["progress"] = state["progress"]
		}
	}
	status["tasks"] = rows
	return status, ctx.Err()
}
