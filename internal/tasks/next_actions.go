package tasks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type budgetError struct{ message string }

func (e *budgetError) Error() string { return e.message }

type projection struct {
	store                  *Store
	request, entries, runs value.Map
	rows                   map[string]value.Map
	order                  []string
	prior                  map[string][]string
	dependencies           map[string][]string
	pending                bool
	gate                   value.Map
}

func (p *projection) capture(ctx context.Context, item value.Map) (Capture, error) {
	descriptor := value.Clone(item).(value.Map)
	if git := value.Obj(value.Obj(descriptor["definition"])["git"]); git != nil {
		pins := value.Obj(p.request["git"])
		if pins == nil {
			return Capture{}, errors.New("current Git pins required")
		}
		maps.Copy(git, pins)
	}
	spec, err := p.store.taskDefinition(ctx, descriptor, true)
	if err != nil {
		return Capture{}, err
	}
	return CaptureSpec(ctx, spec)
}

func (p *projection) dependency(ctx context.Context, key string) value.Map {
	entry := value.Obj(p.entries[key])
	item := value.Obj(entry["managed"])
	if item == nil {
		return nil
	}
	c, err := p.capture(ctx, item)
	if err != nil || c.Key != key || p.store.Describe(c, entry)["reusable"] != true {
		return nil
	}
	saved, err := p.store.Saved(entry)
	if err != nil {
		return nil
	}
	return saved
}

func (p *projection) describe(ctx context.Context, kind string, index int, call value.Map) value.Map {
	req := p.request
	loc := fmt.Sprintf("%s/%d", kind, index)
	row := value.Map{"location": loc, "required": call["required"] != false, "invocation_fingerprint": value.MustDigest(call), "invocation": value.Map{"skill": call["skill"], "required": call["required"] != false}}
	if agent := value.Obj(call["agent"]); agent != nil {
		public := value.Map{}
		for _, name := range []string{"model", "reasoning_effort", "provider", "type", "role"} {
			if value.Text(agent[name]) {
				public[name] = agent[name]
			}
		}
		if len(public) > 0 {
			value.Obj(row["invocation"])["agent"] = public
		}
	}
	definition := value.Obj(value.Obj(req["definitions"])[loc])
	if definition == nil {
		for _, raw := range p.entries {
			item := value.Obj(value.Obj(raw)["managed"])
			if item["kind"] == "skill" && item["selection"] == kind && item["skill"] == req["skill"] && value.Equal(item["index"], index) && (kind != "finalizers" || item["run"] == req["run"]) {
				if definition != nil {
					definition = nil
					break
				}
				definition = value.Obj(item["definition"])
			}
		}
	}
	item := value.Map{"kind": "skill", "skill": req["skill"], "selection": kind, "index": index, "definition": definition, "options": req["options"], "upstream": req["upstream"], "workflow": req["workflow"]}
	if kind == "finalizers" {
		item["run"] = req["run"]
	}
	c, err := p.capture(ctx, item)
	if err != nil {
		row["action"], row["diagnostic"] = "definition_required", diagnostics.Condition("definition_required", loc)
		return row
	}
	entry := value.Obj(p.entries[c.Key])
	status := p.store.Describe(c, entry)
	row["key"], row["fingerprint"] = c.Key, c.Fingerprint
	if entry != nil {
		row["assignment"] = p.store.actionReference(c.Key, "managed")
	}
	if status["result"] != nil {
		row["result"] = status["result"]
	}
	if value.Text(status["reason"]) {
		row["reason"] = status["reason"]
	}
	if entry["claim"] != nil {
		row["claim"] = p.store.actionReference(c.Key, "claim")
		row["action"] = "reconcile_claim"
		return row
	}
	if entry["result"] != nil {
		saved, e := p.store.Saved(entry)
		if status["diagnostic"] != nil {
			row["diagnostic"] = status["diagnostic"]
		}
		if status["execution_diagnostic"] != nil {
			row["action"] = "restore_evidence"
			return row
		}
		if e != nil || status["reason"] == "checklist_stale" {
			row["result_reference"] = p.store.actionReference(c.Key, "result")
			if e == nil {
				row["checklist"] = p.store.actionReference(c.Key, "checklist")
			} else {
				row["reason"] = "result_unavailable"
			}
			code := "evidence_damaged"
			if e != nil {
				switch value.Obj(diagnostics.Failure(e)["diagnostic"])["code"] {
				case "evidence_missing":
					code = "evidence_missing"
				case "evidence_unavailable":
					code = "evidence_unavailable"
				}
			}
			row["action"], row["diagnostic"] = "restore_evidence", diagnostics.Condition(code, c.Key)
			return row
		}
		if status["reusable"] == true {
			row["action"] = "consume_result"
			return row
		}
		if status["analysis_complete"] == true && status["coverage_complete"] != true {
			row["checklist"] = p.store.actionReference(c.Key, "checklist")
			row["action"] = "check_completion"
			if value.Obj(status["checklist"])["outcome"] == "failed" {
				row["action"], row["diagnostic"] = "exhausted_allowance", diagnostics.Condition("allowance_exhausted", c.Key)
			}
			return row
		}
		if row["required"] == false && (saved["status"] == "failed" || saved["status"] == "incomplete") && saved["fingerprint"] == c.Fingerprint && entry["invalidated"] == nil {
			row["action"] = "optional_incomplete"
			return row
		}
		if status["reason"] == "changed_inputs" {
			row["diagnostic"] = diagnostics.Condition("stale_inputs", c.Key)
		}
	}
	flags := value.Obj(value.Obj(req["execution"])[loc])
	o := StartOptions{Run: value.String(req["run"]), Cycle: value.String(flags["cycle"]), Retry: value.Bool(flags["retry"]), CIRepair: value.Bool(flags["ci_repair"]), CIRerun: value.Bool(flags["ci_rerun"]), Head: value.String(value.Obj(req["git"])["head"])}
	if kind == "reviewers" || call["skill"] == reviewerRunner {
		if o.Cycle == "" {
			o.Cycle = value.String(req["cycle"])
		}
		if o.Cycle == "" {
			row["action"], row["reason"] = "blocked_prerequisite", "review_cycle_required"
			return row
		}
	}
	shadow := value.Map{"runs": value.Clone(p.runs)}
	if err := occurrenceOptions(item, req, &o); err != nil {
		row["action"], row["reason"] = "blocked_prerequisite", "invalid_execution"
		return row
	}
	if err := reserve(shadow, c, o); err != nil {
		var exhausted *budgetError
		if errors.As(err, &exhausted) {
			row["action"], row["diagnostic"] = "exhausted_allowance", diagnostics.Condition("allowance_exhausted", "run:"+o.Run)
		} else {
			row["action"], row["reason"] = "blocked_prerequisite", err.Error()
		}
		return row
	}
	row["action"] = "invoke_native"
	return row
}

func (p *projection) applicability(ctx context.Context, row, call, source value.Map) error {
	key, path := value.String(source["key"]), value.String(source["pointer"])
	if len(source) != 2 || !value.Text(key) || !strings.HasPrefix(path, "/") {
		return errors.New("expected original key and applicability pointer")
	}
	if row["action"] == "restore_evidence" || row["action"] == "reconcile_claim" {
		return nil
	}
	var current any = p.dependency(ctx, key)["normalized"]
	for _, part := range strings.Split(path[1:], "/") {
		name := strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		if list := value.List(current); list != nil {
			i, err := strconv.Atoi(name)
			if err != nil || i < 0 || i >= len(list) || strconv.Itoa(i) != name {
				current = nil
				break
			}
			current = list[i]
		} else {
			current = value.Obj(current)[name]
		}
	}
	record := value.Obj(current)
	applies, ok := record["applicable"].(bool)
	refs := value.List(record["evidence"])
	if !ok || !value.Equal(record["invocation"], call) || !value.Text(record["reason"]) || len(refs) == 0 || slices.ContainsFunc(refs, func(v any) bool { return !value.Text(v) }) {
		row["action"], row["reason"] = "blocked_prerequisite", "invalid_applicability_evidence"
	} else if !applies {
		row["action"], row["applicability"] = "not_applicable", source
		delete(row, "diagnostic")
	}
	return nil
}

func (p *projection) plan(ctx context.Context, loader config.Loader) error {
	req := p.request
	owner, repo, up := value.String(req["skill"]), value.String(p.store.Subject["repository"]), value.String(req["upstream"])
	kinds := []string{"tasks", "finalizers"}
	if owner == reviewerRunner {
		kinds = []string{"reviewers"}
	}
	for _, kind := range kinds {
		plan, err := resolveTaskPlan(loader, repo, up, owner, kind, value.Obj(req["options"]), req["workflow"])
		if err != nil {
			return err
		}
		raw := plan.settings[kind]
		if raw == nil {
			continue
		}
		groups, err := config.Groups(raw)
		if err != nil {
			return err
		}
		calls, err := flatCalls(raw)
		if err != nil {
			return err
		}
		index := 0
		for _, group := range groups {
			prior := p.order[:len(p.order):len(p.order)]
			for range group {
				call, err := loader.TaskCall(calls[index], repo, up)
				if err != nil {
					return err
				}
				row := p.describe(ctx, kind, index, call)
				loc := value.String(row["location"])
				if source, ok := value.Obj(req["applicability"])[loc]; ok {
					if err := p.applicability(ctx, row, call, value.Obj(source)); err != nil {
						return err
					}
				}
				p.order = append(p.order, loc)
				p.rows[loc], p.prior[loc] = row, prior
				index++
			}
		}
	}
	for _, field := range []string{"definitions", "execution", "dependencies", "applicability"} {
		for loc, raw := range value.Obj(req[field]) {
			if p.rows[loc] == nil {
				return errors.New("unknown inspection location")
			}
			switch field {
			case "dependencies":
				if value.List(raw) == nil {
					return errors.New("dependency list required")
				}
				for _, v := range value.List(raw) {
					ref := value.String(v)
					if p.rows[ref] == nil && !(strings.HasPrefix(ref, "key:") && p.entries[ref[4:]] != nil) {
						return errors.New("unknown prerequisite")
					}
					p.dependencies[loc] = append(p.dependencies[loc], ref)
				}
			case "execution":
				if value.Obj(raw) == nil {
					return errors.New("execution object required")
				}
				for name, v := range value.Obj(raw) {
					if name == "cycle" && value.Text(v) {
						continue
					}
					if _, ok := v.(bool); !ok || !slices.Contains([]string{"retry", "ci_repair", "ci_rerun"}, name) {
						return errors.New("invalid execution inspection flag")
					}
				}
			case "definitions":
				if value.Obj(raw) == nil {
					return errors.New("definition object required")
				}
			}
		}
	}
	return nil
}

func satisfiedAction(a any) bool {
	return a == "consume_result" || a == "not_applicable" || a == "optional_incomplete"
}

func (p *projection) resolve(ctx context.Context, loc string, visited map[string]bool) error {
	if done, ok := visited[loc]; ok {
		if !done {
			return errors.New("cyclic inspection dependencies")
		}
		return nil
	}
	visited[loc] = false
	unmet := map[string]bool{}
	for _, ref := range append(p.prior[loc], p.dependencies[loc]...) {
		if strings.HasPrefix(ref, "key:") {
			if p.dependency(ctx, ref[4:]) == nil {
				unmet[ref] = true
			}
			continue
		}
		if err := p.resolve(ctx, ref, visited); err != nil {
			return err
		}
		a := p.rows[ref]["action"]
		if a != "consume_result" && (!satisfiedAction(a) || slices.Contains(p.dependencies[loc], ref)) {
			unmet[ref] = true
		}
	}
	row := p.rows[loc]
	switch row["action"] {
	case "reconcile_claim", "restore_evidence", "optional_incomplete", "not_applicable":
	default:
		if len(unmet) > 0 {
			row["retained_action"], row["action"], row["reason"] = row["action"], "blocked_prerequisite", "unmet_prerequisites"
			row["prerequisite_count"], row["prerequisites"] = len(unmet), slices.Sorted(maps.Keys(unmet))[:min(len(unmet), 20)]
		} else if row["action"] != "consume_result" {
			if p.pending {
				row["action"], row["reason"] = "blocked_prerequisite", "publication_recovery_required"
			} else if p.gate != nil && p.gate["release_reviewers"] != true {
				row["action"], row["reason"] = "blocked_prerequisite", "alternatives_prerequisite"
			}
		}
	}
	visited[loc] = true
	return nil
}

func validateInspection(req value.Map, after, limit int) error {
	if after < 0 || limit < 1 || limit > 100 || !value.Text(req["skill"]) || !value.Text(req["run"]) {
		return errors.New("expected skill, run, nonnegative offset and limit 1 to 100")
	}
	for key, v := range req {
		switch key {
		case "run", "skill", "cycle", "upstream":
			if !value.Text(v) {
				return errors.New("nonempty inspection identity required")
			}
		case "definitions", "dependencies", "applicability", "execution", "workflow", "options":
			if value.Obj(v) == nil {
				return errors.New("inspection object required")
			}
		case "git":
			pins := value.Obj(v)
			if pins["head"] == nil || pins["target"] == nil {
				return errors.New("head and target required")
			}
			for field, raw := range pins {
				sha := value.String(raw)
				if field != "head" && field != "target" && field != "base" || len(sha) != 40 || strings.Trim(sha, "abcdef0123456789") != "" {
					return errors.New("invalid inspection Git pins")
				}
			}
		case "publications":
			if value.List(v) == nil {
				return errors.New("publication list required")
			}
		default:
			return errors.New("unsupported inspection field")
		}
	}
	return nil
}

// NextActions is advisory only. Publication recoveries come from the private
// journal adapter. No task is started and budget checks use disposable copies.
func (s *Store) NextActions(ctx context.Context, req value.Map, recoveries []any, after, limit int) (value.Map, error) {
	if err := validateInspection(req, after, limit); err != nil {
		return nil, err
	}
	policy, ok := ctx.Value(taskPolicyKey{}).(taskPolicy)
	if !ok {
		return nil, errors.New("live task policy required")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	run := value.String(req["run"])
	if owner, id, err := s.developmentBudgetOwner(m); err != nil || owner != nil && id != run {
		return nil, errors.Join(err, errors.New("inspection requires original development run"))
	}
	runs, err := s.budgetRuns(m)
	if err != nil {
		return nil, err
	}
	p := projection{store: s, request: req, entries: value.Obj(m["entries"]), runs: runs, rows: map[string]value.Map{}, prior: map[string][]string{}, dependencies: map[string][]string{}, pending: len(recoveries) > 0}
	items := append([]any{}, recoveries...)
	for _, key := range slices.Sorted(maps.Keys(p.entries)) {
		if value.Obj(p.entries[key])["claim"] != nil {
			items = append(items, value.Map{"action": "reconcile_claim", "key": key, "claim": s.actionReference(key, "claim"), "diagnostic": diagnostics.Condition("active_claim", key)})
		}
	}
	if err := p.plan(ctx, policy.loader); err != nil {
		return nil, err
	}
	item := value.Merge(req, value.Map{"kind": "skill"})
	if governingOwner(item) != "" {
		gate, err := s.inspectAlternatives(ctx, policy, item)
		if err != nil {
			p.gate = value.Map{"outcome": "recovery_required", "release_reviewers": false, "diagnostic": diagnostics.Failure(err, s.Manifest())["diagnostic"]}
		} else {
			p.gate = compactGate(gate)
			refs := value.Obj(gate["references"])
			for _, label := range slices.Sorted(maps.Keys(refs)) {
				items = append(items, value.Map{"action": "consume_result", "design_context": true, "label": label, "key": refs[label]})
			}
			for _, path := range value.List(gate["governing_evidence"]) {
				items = append(items, value.Map{"action": "consume_result", "design_context": true, "result": path})
			}
		}
	}
	complete := !p.pending && (p.gate == nil || p.gate["release_reviewers"] == true)
	for _, raw := range items {
		if value.Obj(raw)["action"] == "reconcile_claim" {
			complete = false
		}
	}
	visited := map[string]bool{}
	for _, loc := range p.order {
		if err := p.resolve(ctx, loc, visited); err != nil {
			return nil, err
		}
		row := p.rows[loc]
		complete = complete && satisfiedAction(row["action"])
		items = append(items, row)
	}
	var budget value.Map
	if state := value.Obj(runs[run]); state != nil {
		budget, err = ReviewBudget(state)
		if err != nil {
			return nil, err
		}
	}
	begin := min(after, len(items))
	end := begin + min(limit, len(items)-begin)
	var next any
	if end < len(items) {
		next = end
	}
	return value.Map{"contract": 1, "subject": s.Subject, "run": run, "manifest": s.Manifest(), "readiness_established": false, "selected_complete": complete, "alternatives": p.gate, "review_budget": budget, "items": items[begin:end], "total": len(items), "next_after": next}, ctx.Err()
}

func (s *Store) actionReference(key, field string) value.Map {
	return value.Map{"manifest": s.Manifest(), "pointer": taskPointer([]string{"entries", key, field})}
}

func (s *Store) inspectAlternatives(ctx context.Context, policy taskPolicy, item value.Map) (value.Map, error) {
	owner := governingOwner(item)
	options := value.Obj(item["options"])
	if workflow := value.Obj(item["workflow"]); workflow != nil {
		options = value.Obj(workflow["options"])
	}
	settings, err := policy.loader.Effective(owner, value.String(s.Subject["repository"]), value.String(item["upstream"]), options)
	if err != nil {
		return nil, err
	}
	rules := value.Obj(settings.Options["alternatives"])
	if rules["enabled"] == false {
		return value.Map{"outcome": "disabled", "release_reviewers": true}, nil
	}
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return nil, errors.New("PR task inspection requires an alternatives controller")
	}
	return controller.Governing(ctx, s, owner, rules)
}

func compactGate(plan value.Map) value.Map {
	result := value.Map{}
	for _, key := range []string{"outcome", "release_reviewers", "stage", "design_context", "current_alignment_required"} {
		if v, ok := plan[key]; ok {
			result[key] = v
		}
	}
	if next := value.Obj(plan["next_task"]); next != nil {
		identity := value.Map{}
		for _, key := range []string{"key", "kind", "skill", "stage", "decision"} {
			if value.Text(next[key]) {
				identity[key] = next[key]
			}
		}
		result["next_task"] = identity
	}
	return result
}
