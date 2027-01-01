package tasks

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type taskPolicyKey struct{}
type taskPolicy struct {
	loader    config.Loader
	directory string
}

// WithTaskPolicy selects the checkout and configuration roots for all
// captures in a standalone task command, including reassessment recaptures.
func WithTaskPolicy(ctx context.Context, loader config.Loader, directory string) context.Context {
	return context.WithValue(ctx, taskPolicyKey{}, taskPolicy{loader, directory})
}

func (p taskPolicy) guidance(ctx context.Context, spec value.Map, repo string) (config.TaskGuidance, error) {
	directory := p.directory
	if checkout := value.String(value.Obj(spec["git"])["checkout"]); checkout != "" {
		directory = checkout
	}
	return p.loader.TaskGuidance(ctx, directory, repo)
}

// BindTaskGuidance prepares an updated spec without rewriting the input.
func BindTaskGuidance(ctx context.Context, spec value.Map) (value.Map, error) {
	p, ok := ctx.Value(taskPolicyKey{}).(taskPolicy)
	if !ok {
		return nil, errors.New("task policy context required")
	}
	identity, err := RepositoryIdentity(value.String(spec["repository"]))
	if err != nil {
		return nil, err
	}
	live, err := p.guidance(ctx, spec, value.String(identity["repository"]))
	if err != nil {
		return nil, err
	}
	next := value.Clone(spec).(value.Map)
	if live.Binding == nil {
		delete(next, "instruction_policy")
	} else {
		next["instruction_policy"] = live.Binding
	}
	if _, err = CaptureSpec(ctx, next); err != nil {
		return nil, err
	}
	return next, nil
}

func validateTaskPolicy(ctx context.Context, spec value.Map, repo string) (map[string]bool, error) {
	if spec["behavior_assets"] != nil && spec["behavior_configuration"] == nil {
		return nil, errors.New("behavior assets require live role selection")
	}
	p, ok := ctx.Value(taskPolicyKey{}).(taskPolicy)
	if !ok {
		if spec["instruction_policy"] != nil || spec["behavior_configuration"] != nil || spec["skill_options_configuration"] != nil || spec["skill_configuration"] != nil || spec["configuration"] != nil {
			return nil, errors.New("live task policy required for captured configuration")
		}
		return nil, nil
	}
	// Standalone assignments carry user invocation syntax. Internal managed
	// captures already hold the resolved invocation with default fields.
	options := value.Obj(spec["options"])
	if invocation, ok := options["invocation"]; ok {
		if _, err := config.ParseInvocation(invocation); err != nil {
			return nil, err
		}
	}
	live, err := p.guidance(ctx, spec, repo)
	if err != nil {
		return nil, err
	}
	if (live.Binding != nil || spec["instruction_policy"] != nil) && !value.Equal(live.Binding, spec["instruction_policy"]) {
		return nil, diagnostics.Bind(errors.New("repository instruction selection changed; rebuild assignment with task bind"), "stale_inputs")
	}
	if raw := spec["behavior_configuration"]; raw != nil {
		selection := value.Obj(raw)
		if err := validateBehaviorSelection(selection); err != nil {
			return nil, err
		}
		result, err := p.loader.Behavior(value.String(selection["skill"]), value.String(selection["role"]), repo, value.String(selection["upstream"]), value.Obj(selection["behavior"]), value.Obj(selection["options"]))
		if err != nil {
			return nil, err
		}
		if assets, exists := spec["behavior_assets"]; exists {
			current, err := result.AssetDigests()
			if err != nil {
				return nil, err
			}
			if !value.Equal(assets, current) {
				return nil, diagnostics.Bind(errors.New("consumed behavior assets changed"), "stale_inputs")
			}
		}
		if value.MustDigest(result.Prompt) != options["behavior"] {
			return nil, diagnostics.Bind(errors.New("consumed task role behavior changed"), "stale_inputs")
		}
	}
	if err := validateSkillOptions(p.loader, spec, repo); err != nil {
		return nil, err
	}
	if err := validateSkillSelection(p.loader, spec, repo); err != nil {
		return nil, err
	}
	if err := validateProcessSelection(p.loader, spec, repo); err != nil {
		return nil, err
	}
	return live.Excluded, nil
}

// A task consumes a single role. Sibling role changes do not invalidate it.
func narrowTaskCall(raw value.Map, role string) value.Map {
	call := value.Clone(raw).(value.Map)
	delete(call, "behavior")
	if local, ok := value.Obj(raw["behavior"])[role]; ok {
		call["behavior"] = value.Map{role: local}
	}
	return call
}

func validateSkillOptions(loader config.Loader, spec value.Map, repo string) error {
	raw := spec["skill_options_configuration"]
	if raw == nil {
		return nil
	}
	binding := value.Obj(raw)
	skill := value.String(binding["skill"])
	if !value.Text(skill) || !strings.EqualFold(value.String(binding["repository"]), repo) || value.Obj(binding["options"]) == nil {
		return errors.New("malformed skill option configuration binding")
	}
	if _, ok := binding["upstream"]; !ok || binding["upstream"] != nil && !value.Text(binding["upstream"]) {
		return errors.New("invalid skill upstream")
	}
	upstream := value.String(binding["upstream"])
	options := value.Obj(spec["options"])
	call, selected := binding["call"]
	if selected && len(binding) != 5 || !selected && len(binding) != 4 {
		return errors.New("unexpected skill option binding fields")
	}
	if selected {
		role := value.String(value.Obj(spec["behavior_configuration"])["role"])
		if role == "" {
			role = "default"
		}
		configured, err := loader.TaskCall(call, repo, upstream)
		if err != nil {
			return err
		}
		if configured["skill"] != skill || !value.Equal(narrowTaskCall(configured, role), options["invocation"]) {
			return errors.New("selected skill invocation changed")
		}
	}
	actual, err := loader.Effective(skill, repo, upstream, value.Obj(binding["options"]))
	if err != nil {
		return err
	}
	if !sameTaskOptions(actual.Options, options["configured"]) {
		return errors.New("selected skill options changed")
	}
	return nil
}

func selectedOccurrence(plan any, index any) (any, error) {
	calls, err := flatCalls(plan)
	if err != nil {
		return nil, err
	}
	n := value.Int(index)
	if !value.Equal(n, index) || n < 0 || n >= len(calls) {
		return nil, errors.New("invalid task position in selected plan")
	}
	return calls[n], nil
}

func validateSkillSelection(loader config.Loader, spec value.Map, repo string) error {
	raw := spec["skill_configuration"]
	if raw == nil {
		return nil
	}
	binding := value.Obj(raw)
	for _, key := range []string{"skill", "kind", "index", "repository", "upstream", "options", "owner_limits", "owner_permissions"} {
		if _, ok := binding[key]; !ok {
			return errors.New("incomplete task skill selection")
		}
	}
	fields := 8
	if _, ok := binding["workflow"]; ok {
		if value.Obj(binding["workflow"]) == nil {
			return errors.New("invalid reviewer workflow")
		}
		fields++
	}
	if len(binding) != fields || !strings.EqualFold(value.String(binding["repository"]), repo) || binding["upstream"] != nil && !value.Text(binding["upstream"]) || binding["options"] != nil && value.Obj(binding["options"]) == nil {
		return errors.New("unsupported task skill selection")
	}
	kind := value.String(binding["kind"])
	if kind != "tasks" && kind != "reviewers" && kind != "finalizers" {
		return errors.New("unknown task skill plan")
	}
	upstream := value.String(binding["upstream"])
	skill := value.String(binding["skill"])
	owner, err := resolveTaskPlan(loader, repo, upstream, skill, kind, value.Obj(binding["options"]), binding["workflow"])
	if err != nil {
		return err
	}
	rawCall, err := selectedOccurrence(owner.settings[kind], binding["index"])
	if err != nil {
		return err
	}
	call, err := loader.TaskCall(rawCall, repo, upstream)
	if err != nil {
		return err
	}
	role := value.String(value.Obj(spec["behavior_configuration"])["role"])
	if role == "" {
		role = "default"
	}
	call = narrowTaskCall(call, role)
	configured := value.Obj(call["options"])
	if configured == nil {
		configured = value.Map{}
	}
	if skill := value.String(call["skill"]); skill != "" {
		resolved, err := loader.Effective(skill, repo, upstream, configured)
		if err != nil {
			return err
		}
		configured = resolved.Options
	}
	options := value.Obj(spec["options"])
	if owner.parent != nil {
		if options["workflow_assignment"] != value.MustDigest(owner.parent) {
			return errors.New("reviewer workflow assignment changed")
		}
	} else if options["workflow_assignment"] != nil {
		return errors.New("unexpected reviewer parent")
	}
	if composedRunner(skill, kind, value.String(call["skill"])) {
		configured, err = composeReviewers(loader, repo, upstream, configured, value.Obj(owner.settings["simplification"]))
		if err != nil {
			return err
		}
		expected := value.Map{"skill": skill, "index": binding["index"], "options": binding["options"]}
		if binding["options"] == nil {
			expected["options"] = value.Map{}
		}
		if !value.Equal(options["workflow"], expected) {
			return errors.New("reviewer workflow selection changed")
		}
	}
	if !value.Equal(call, options["invocation"]) || !sameTaskOptions(configured, options["configured"]) {
		return errors.New("selected skill assignment changed")
	}
	for _, field := range []string{"permissions", "limits"} {
		current := value.Obj(owner.settings[field])
		if current == nil {
			current = value.Map{}
		}
		if !value.Equal(binding["owner_"+field], options["process_"+field]) {
			return errors.New("execution policy differs from selected skill owner")
		}
		if field == "permissions" && sameTaskPermissions(current, binding["owner_permissions"]) {
			continue
		}
		if !value.Equal(current, binding["owner_"+field]) {
			return errors.New("selected skill owner policy changed")
		}
	}
	return nil
}

func validateProcessSelection(loader config.Loader, spec value.Map, repo string) error {
	if spec["configuration"] == nil {
		return nil
	}
	selection := value.Obj(spec["configuration"])
	process, defaults, err := loader.TaskProcess(selection, repo)
	if err != nil {
		return err
	}
	options := value.Obj(spec["options"])
	raw, err := processOccurrence(selection, process, defaults)
	if err != nil {
		return err
	}
	call, err := config.ProcessCall(raw, defaults)
	if err != nil {
		return err
	}
	role := value.String(value.Obj(spec["behavior_configuration"])["role"])
	if role == "" {
		role = "default"
	}
	if !value.Equal(narrowTaskCall(call, role), options["invocation"]) {
		return errors.New("configured process invocation changed")
	}
	limits := process["limits"]
	if limits == nil {
		limits, _ = processLimits()
	}
	if !value.Equal(limits, options["process_limits"]) {
		return errors.New("process limits changed")
	}
	if supplied, ok := options["process_permissions"]; ok {
		permissions := process["permissions"]
		if permissions == nil {
			permissions = value.Map{}
		}
		if !sameTaskPermissions(value.Obj(permissions), supplied) {
			return errors.New("process permissions changed")
		}
	}
	if finalization, ok := options["finalization"]; ok {
		plan := process["finalizers"]
		if plan == nil {
			plan = []any{}
		}
		if !value.Equal(plan, value.Obj(finalization)["plan"]) {
			return errors.New("process finalization changed")
		}
	}
	if phase, ok := options["hook_phase"]; ok {
		occurrence := value.Obj(value.Obj(phase)["occurrence"])
		if selection["kind"] != "hook" || occurrence["phase"] != selection["phase"] || occurrence["process"] != selection["process"] || !value.Text(occurrence["cycle"]) || !value.Equal(selection["index"], value.Obj(options["cycle_hook"])["index"]) {
			return errors.New("hook occurrence changed")
		}
		calls := []any{}
		for _, item := range value.List(value.Obj(process["hooks"])[value.String(selection["phase"])]) {
			current, err := config.ProcessCall(item, defaults)
			if err != nil {
				return err
			}
			calls = append(calls, current)
		}
		if !value.Equal(calls, value.Obj(phase)["hooks"]) {
			return errors.New("configured hook list changed")
		}
	} else if selection["kind"] == "hook" {
		return errors.New("hook phase snapshot required")
	}
	return nil
}

func processOccurrence(selection, process, defaults value.Map) (any, error) {
	index, task, phase := selection["index"], selection["task"], selection["phase"]
	tasks := value.Obj(process["tasks"])
	switch selection["kind"] {
	case "coordinator":
		if task == nil && index == nil && phase == nil {
			return process["coordinator"], nil
		}
	case "task":
		if value.Text(task) && index == nil && phase == nil {
			return tasks[value.String(task)], nil
		}
	case "finalizer":
		if task == nil && phase == nil {
			return selectedOccurrence(process["finalizers"], index)
		}
	case "hook":
		if task == nil && (phase == "before_cycle" || phase == "after_cycle") {
			hooks := value.List(value.Obj(process["hooks"])[value.String(phase)])
			n := value.Int(index)
			if value.Equal(index, n) && n >= 0 && n < len(hooks) {
				return hooks[n], nil
			}
		}
	case "reviewer":
		if task != nil || phase != nil {
			break
		}
		owner := tasks["review_changes"]
		if owner == nil {
			owner = process["coordinator"]
		}
		call, err := config.ProcessCall(owner, defaults)
		if err != nil {
			return nil, err
		}
		reviewers := value.Obj(call["options"])["reviewers"]
		if reviewers == nil {
			settings, err := config.Defaults("dk-workflows:dk-pr-reviewers-run")
			if err != nil {
				return nil, err
			}
			reviewers = settings["reviewers"]
		}
		return selectedOccurrence(reviewers, index)
	}
	return nil, errors.New("invalid task process position")
}

// Earlier task records predate the Go-only dismissal permission. Its
// absence is equivalent only to the disabled default.
func sameTaskPermissions(current value.Map, retained any) bool {
	if current["dismiss_suggestions"] == false {
		if _, present := value.Obj(retained)["dismiss_suggestions"]; !present {
			current = value.Clone(current).(value.Map)
			delete(current, "dismiss_suggestions")
		}
	}
	return value.Equal(current, retained)
}
func sameTaskOptions(current value.Map, retained any) bool {
	if permissions := value.Obj(current["permissions"]); permissions != nil && sameTaskPermissions(permissions, value.Obj(retained)["permissions"]) {
		current = value.Clone(current).(value.Map)
		current["permissions"] = value.Obj(retained)["permissions"]
	}
	return value.Equal(current, retained)
}

func validateBehaviorSelection(selection value.Map) error {
	for key := range selection {
		switch key {
		case "skill", "role", "upstream", "behavior", "options":
		default:
			return errors.New("unknown task behavior selection field")
		}
	}
	if !value.Text(selection["skill"]) || !value.Text(selection["role"]) || selection["upstream"] != nil && !value.Text(selection["upstream"]) {
		return errors.New("invalid task behavior selection")
	}
	for _, name := range []string{"options", "behavior"} {
		if v, ok := selection[name]; ok && value.Obj(v) == nil {
			return errors.New("invalid task behavior options")
		}
	}
	return nil
}
