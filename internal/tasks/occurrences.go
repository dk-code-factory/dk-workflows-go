package tasks

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func taskKind(item value.Map) string {
	if _, ok := item["kind"]; !ok {
		return "task"
	}
	return value.String(item["kind"])
}
func occurrenceTask(item value.Map) bool {
	switch taskKind(item) {
	case "hook", "completion", "finalizer":
		return true
	case "skill":
		return item["selection"] == "finalizers"
	}
	return false
}

func occurrenceOptions(item value.Map, request value.Map, o *StartOptions) error {
	if !occurrenceTask(item) {
		return nil
	}
	if !value.Text(o.Run) || o.Retry || o.CIRepair || o.CIRerun {
		return errors.New("occurrence requires its run without retry or CI reservations")
	}
	if run, ok := item["run"]; ok && run != o.Run {
		return errors.New("occurrence run changed")
	}
	item["run"] = o.Run
	if taskKind(item) == "hook" {
		if !value.Text(request["cycle"]) || len(value.List(request["tasks"])) != 1 {
			return errors.New("prepare one ordered hook with a cycle")
		}
		if cycle, ok := item["cycle"]; ok && cycle != request["cycle"] {
			return errors.New("hook cycle changed")
		}
		item["cycle"] = request["cycle"]
	}
	o.Cycle = ""
	return nil
}

func taskDescriptorFields(item value.Map) error {
	fields := map[string][]string{
		"alternatives":          {"skill", "stage", "dependencies", "options", "upstream", "reassessment"},
		"architecture":          {"skill", "stage", "dependencies", "options", "upstream", "reassessment"},
		"task":                  {},
		"invocation":            {"selection", "task", "index", "process", "upstream"},
		"assessed-alternatives": {"skill", "stage", "decision", "dependencies", "options", "policy_options", "alternatives_options", "upstream", "answer"},
		"hook":                  {"run", "cycle", "phase", "index", "process", "upstream"},
		"finalizer":             {"run", "process", "finalizer", "index", "upstream"},
		"completion":            {"run", "options", "upstream"},
		"skill":                 {"run", "skill", "selection", "index", "options", "upstream", "workflow"},
	}
	allowed, ok := fields[taskKind(item)]
	if !ok {
		return errors.New("specialized descriptor requires its workflow controller")
	}
	for k := range item {
		if k != "kind" && k != "definition" && !slices.Contains(allowed, k) {
			return errors.New("unsupported task descriptor field: " + k)
		}
	}
	if item["upstream"] != nil && !value.Text(item["upstream"]) || item["options"] != nil && value.Obj(item["options"]) == nil {
		return errors.New("invalid invocation scope or options")
	}
	if occurrenceTask(item) && !value.Text(item["run"]) {
		return errors.New("occurrence run required")
	}
	return nil
}

func flatCalls(plan any) ([]any, error) {
	if _, err := config.Groups(plan); err != nil {
		return nil, err
	}
	calls := []any{}
	for _, raw := range value.List(plan) {
		group := value.List(raw)
		if group == nil {
			group = value.List(value.Obj(raw)["parallel"])
		}
		if group == nil {
			group = []any{raw}
		}
		calls = append(calls, group...)
	}
	return calls, nil
}

func occurrenceBehavior(d, call value.Map, role string, upstream any) {
	identity := value.String(d["skill_identity"])
	if !slices.Contains(config.Catalog(), config.CanonicalSkill(identity)) {
		return
	}
	selection := value.Map{"skill": identity, "role": role, "upstream": upstream}
	for _, k := range []string{"options", "behavior"} {
		if v, ok := call[k]; ok {
			selection[k] = v
		}
	}
	d["behavior"] = selection
}

func mergeTaskInstructions(d, call value.Map) {
	original, extra := value.String(d["assigned_instructions"]), value.String(call["instructions"])
	if extra == "" || original == extra {
		return
	}
	if original == "" {
		d["assigned_instructions"] = extra
		return
	}
	d["assigned_instructions"] = original + "\n\nAdditional configured instructions:\n" + extra
}

func skillOptions(loader config.Loader, repo string, upstream any, call, options value.Map) (value.Map, error) {
	skill := value.String(call["skill"])
	supplied := value.Obj(call["options"])
	if supplied == nil {
		supplied = value.Map{}
	}
	if skill == "" {
		options["configured"] = supplied
		return nil, nil
	}
	actual, err := loader.Effective(skill, repo, value.String(upstream), supplied)
	if err != nil {
		return nil, err
	}
	options["configured"] = actual.Options
	return value.Map{"skill": skill, "repository": repo, "upstream": upstream, "options": supplied}, nil
}

func processDefinition(loader config.Loader, repo string, item, d value.Map) (value.Map, error) {
	kind := taskKind(item)
	name := value.String(item["process"])
	if name == "" {
		name = "pr-fix"
	}
	selector := value.Map{"kind": kind, "process": name, "task": nil, "index": item["index"], "phase": item["phase"], "upstream": item["upstream"], "sources": []any{}}
	if kind == "invocation" {
		if !value.Text(item["process"]) || !slices.Contains([]string{"task", "reviewer", "coordinator"}, value.String(item["selection"])) {
			return nil, errors.New("named process and invocation kind required")
		}
		selector["kind"], selector["task"] = item["selection"], item["task"]
	}
	process, defaults, err := loader.TaskProcess(selector, repo)
	if err != nil {
		return nil, err
	}
	var finalizers []any
	if kind == "finalizer" {
		finalizers, err = flatCalls(process["finalizers"])
		if err != nil {
			return nil, err
		}
		if skill := item["finalizer"]; skill != nil {
			if !value.Text(skill) {
				return nil, errors.New("finalizer skill required")
			}
			matches := 0
			for index, raw := range finalizers {
				if raw == skill || value.Obj(raw)["skill"] == skill {
					matches++
					selector["index"] = index
				}
			}
			if matches != 1 {
				return nil, errors.New("finalizer reference must select exactly one occurrence")
			}
		}
	}
	raw, err := processOccurrence(selector, process, defaults)
	if err != nil {
		return nil, err
	}
	call, err := config.ProcessCall(raw, defaults)
	if err != nil {
		return nil, err
	}
	identity := value.String(d["skill_identity"])
	runner := value.String(call["skill"])
	if runner == "" {
		runner = value.String(process["coordinator"])
		if runner == "" {
			runner = value.String(value.Obj(process["coordinator"])["skill"])
		}
	}
	if identity != runner {
		return nil, errors.New("task definition does not match selected runner")
	}
	role := "default"
	if selector["kind"] == "task" && selector["task"] == "verify_findings" {
		role = "finding-verification"
	}
	call = narrowTaskCall(call, role)
	options := value.Map{"invocation": call, "execution": d["options"], "process_limits": process["limits"], "process_permissions": process["permissions"]}
	if options["process_limits"] == nil {
		options["process_limits"], _ = processLimits()
	}
	if options["process_permissions"] == nil {
		options["process_permissions"] = value.Map{}
	}
	binding, err := skillOptions(loader, repo, item["upstream"], call, options)
	if err != nil {
		return nil, err
	}
	if kind == "hook" {
		occurrence := value.Map{"process": name, "run": item["run"], "cycle": item["cycle"], "phase": item["phase"]}
		position := value.Merge(occurrence, value.Map{"index": item["index"]})
		hooks := []any{}
		for _, raw := range value.List(value.Obj(process["hooks"])[value.String(item["phase"])]) {
			hook, err := config.ProcessCall(raw, defaults)
			if err != nil {
				return nil, err
			}
			hooks = append(hooks, hook)
		}
		options["cycle_hook"] = position
		options["hook_phase"] = value.Map{"occurrence": occurrence, "hooks": hooks}
		d["responsibility"] = "cycle-hook:" + value.MustDigest(position)
		if !value.Text(d["assigned_instructions"]) && !value.Text(call["instructions"]) {
			d["assigned_instructions"] = "Execute the configured hook skill and return original evidence and explicit completion."
		}
	} else if kind == "finalizer" {
		occurrence := value.Map{"run": item["run"], "skill": identity}
		if call["skill"] == nil {
			occurrence["index"] = selector["index"]
		} else {
			total, ordinal := 0, 0
			for index, raw := range finalizers {
				if raw == identity || value.Obj(raw)["skill"] == identity {
					total++
					if index < value.Int(selector["index"]) {
						ordinal++
					}
				}
			}
			if total > 1 {
				occurrence["ordinal"] = ordinal
			}
		}
		d["responsibility"] = "finalizer:" + value.MustDigest(occurrence)
		options["finalization"] = value.Merge(occurrence, value.Map{"plan": process["finalizers"]})
	} else {
		if selector["kind"] == "task" {
			options["configured_task"] = item["task"]
			if _, ok := d["responsibility"]; !ok {
				d["responsibility"] = item["task"]
				if role == "finding-verification" {
					d["responsibility"] = role
				}
			}
		}
		if selector["kind"] == "reviewer" || role == "finding-verification" {
			delete(options, "process_permissions")
		}
	}
	d["options"] = options
	mergeTaskInstructions(d, call)
	occurrenceBehavior(d, call, role, item["upstream"])
	fields := value.Map{"configuration": selector}
	if binding != nil {
		fields["skill_options_configuration"] = binding
	}
	return fields, nil
}

func skillDefinition(loader config.Loader, repo string, item, d value.Map) (value.Map, error) {
	owner := value.String(item["skill"])
	selection := value.String(item["selection"])
	supplied := value.Obj(item["options"])
	upstream := value.String(item["upstream"])
	if taskKind(item) == "completion" {
		owner = "dk-workflows:dk-pr-fix"
		if d["skill_identity"] != owner {
			return nil, errors.New("completion requires the fix coordinator")
		}
		options := value.Map{"execution": d["options"]}
		call := value.Map{"skill": owner, "options": supplied}
		binding, err := skillOptions(loader, repo, item["upstream"], call, options)
		if err != nil {
			return nil, err
		}
		options["completion_plan"] = value.Obj(options["configured"])["finalizers"]
		d["options"], d["cacheable"] = options, false
		d["responsibility"] = "workflow-completion:" + value.MustDigest(value.Map{"run": item["run"]})
		if supplied == nil {
			call["options"] = value.Map{}
		}
		occurrenceBehavior(d, call, "completion", item["upstream"])
		return value.Map{"skill_options_configuration": binding}, nil
	}
	if selection != "tasks" && selection != "reviewers" && selection != "finalizers" {
		return nil, errors.New("invalid skill selection")
	}
	effective, err := resolveTaskPlan(loader, repo, upstream, owner, selection, supplied, item["workflow"])
	if err != nil {
		return nil, err
	}
	plan := effective.settings[selection]
	raw, err := selectedOccurrence(plan, item["index"])
	if err != nil {
		return nil, err
	}
	call, err := loader.TaskCall(raw, repo, upstream)
	if err != nil {
		return nil, err
	}
	runner := value.String(call["skill"])
	if runner == "" {
		runner = owner
	}
	if d["skill_identity"] != runner {
		return nil, errors.New("skill selection requires exact configured runner")
	}
	role := value.String(value.Obj(d["behavior"])["role"])
	if role == "" {
		role = "default"
		if d["responsibility"] == "finding-verification" {
			role = "finding-verification"
		}
	}
	call = narrowTaskCall(call, role)
	composed := composedRunner(owner, selection, runner)
	occurrence := value.Map{"owner": owner, "kind": selection, "index": item["index"]}
	responsibility := value.String(d["responsibility"])
	if selection == "reviewers" {
		flat, err := flatCalls(plan)
		if err != nil {
			return nil, err
		}
		identity := value.Clone(call).(value.Map)
		delete(identity, "behavior")
		repeat := 0
		for _, earlier := range flat[:value.Int(item["index"])] {
			resolved, err := loader.TaskCall(earlier, repo, upstream)
			if err != nil {
				return nil, err
			}
			delete(resolved, "behavior")
			if value.Equal(identity, resolved) {
				repeat++
			}
		}
		occurrence = value.Map{"call": identity, "repeat": repeat}
		if effective.simplification && value.Int(item["index"]) == len(flat)-1 {
			composed = true
			occurrence = value.Map{"simplification": true}
		}
		if rawRole, ok := call["role"]; ok && rawRole != "reviewer" {
			return nil, errors.New("reviewer may not assume another role")
		}
		if responsibility == "" {
			responsibility = "content-review"
		}
	} else {
		if selection == "finalizers" {
			occurrence["run"] = item["run"]
		}
		if responsibility == "" {
			responsibility = "skill-task"
		}
	}
	if _, override := value.Obj(d["resources"])["simplification_runtime"]; composed && override {
		return nil, errors.New("reserved simplification resource label")
	}
	d["responsibility"] = responsibility + ":" + value.MustDigest(occurrence)
	options := value.Map{"invocation": call, "execution": d["options"]}
	if _, err = skillOptions(loader, repo, item["upstream"], call, options); err != nil {
		return nil, err
	}
	binding := value.Map{"skill": owner, "kind": selection, "index": item["index"], "repository": repo, "upstream": item["upstream"], "options": item["options"]}
	if effective.parent != nil {
		native, err := NativeRequired(value.Map{"task": value.Map{"id": d["responsibility"]}, "skill": value.Map{"identity": runner}, "native_review": d["native_review"]})
		if err != nil || !native {
			return nil, diagnostics.Bind(errors.New("workflow reviewer requires native execution evidence"), "execution_contract_missing")
		}
		binding["workflow"] = item["workflow"]
		options["workflow_assignment"] = value.MustDigest(effective.parent)
		mergeTaskInstructions(d, effective.parent)
	}
	if composedRunner(owner, selection, runner) {
		options["configured"], err = composeReviewers(loader, repo, upstream, value.Obj(options["configured"]), value.Obj(effective.settings["simplification"]))
		if err != nil {
			return nil, err
		}
		workflow := value.Map{"skill": owner, "index": item["index"], "options": supplied}
		if supplied == nil {
			workflow["options"] = value.Map{}
		}
		options["workflow"] = workflow
	}
	for _, name := range []string{"limits", "permissions"} {
		policy := value.Obj(effective.settings[name])
		if policy == nil {
			policy = value.Map{}
		}
		options["process_"+name] = policy
		binding["owner_"+name] = policy
	}
	d["options"] = options
	mergeTaskInstructions(d, call)
	occurrenceBehavior(d, call, role, item["upstream"])
	return value.Map{"skill_configuration": binding}, nil
}
