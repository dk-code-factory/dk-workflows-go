package tasks

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type preparedTask struct {
	descriptor, assignment value.Map
	previous               any
}

func absoluteTaskPaths(definition value.Map, base string) error {
	absolute := func(name string) (string, error) {
		if !filepath.IsAbs(name) {
			name = filepath.Join(base, name)
		}
		return filepath.Abs(name)
	}
	for _, name := range []string{"inputs", "instructions", "resources"} {
		paths := value.Obj(definition[name])
		if paths == nil {
			return errors.New("definition requires resource, input and instruction maps")
		}
		for label, raw := range paths {
			if !value.Text(raw) {
				return errors.New("task resource path required")
			}
			path, err := absolute(value.String(raw))
			if err != nil {
				return err
			}
			paths[label] = path
		}
	}
	if raw, ok := definition["git"]; ok {
		git := value.Obj(raw)
		if !value.Text(git["checkout"]) {
			return errors.New("task Git checkout required")
		}
		abs, err := absolute(value.String(git["checkout"]))
		if err != nil {
			return err
		}
		git["checkout"] = abs
	}
	return nil
}

func bindTaskBehavior(loader config.Loader, spec, definition value.Map) error {
	identity := config.CanonicalSkill(value.String(definition["skill_identity"]))
	selection := value.Obj(definition["behavior"])
	if raw, ok := definition["behavior"]; ok && raw != nil && selection == nil {
		return errors.New("invalid behavior selection")
	}
	if !slices.Contains(config.Catalog(), identity) {
		if len(selection) > 0 {
			return errors.New("external task behavior belongs to its plugin")
		}
		return nil
	}
	task, options := value.Obj(spec["task"]), value.Obj(spec["options"])
	if selection == nil {
		role := "default"
		responsibility, _, _ := strings.Cut(value.String(task["id"]), ":")
		candidate := map[string]string{"finding-verification": "finding-verification", "workflow-completion": "completion", "finding-fix": "finding-fix", "ci-failure-diagnosis": "failure-diagnosis"}[responsibility]
		roles, err := config.Roles(identity)
		if err != nil {
			return err
		}
		if roles[candidate] != "" {
			role = candidate
		}
		selection = value.Map{"role": role}
		call := value.Obj(options["invocation"])
		for _, k := range []string{"options", "behavior"} {
			if v, ok := call[k]; ok {
				selection[k] = v
			}
		}
	}
	selection = value.Merge(value.Map{"skill": identity, "role": "default"}, selection)
	if err := validateBehaviorSelection(selection); err != nil {
		return err
	}
	role := value.String(selection["role"])
	resolved, err := loader.Behavior(value.String(selection["skill"]), role, value.String(spec["repository"]), value.String(selection["upstream"]), value.Obj(selection["behavior"]), value.Obj(selection["options"]))
	if err != nil {
		return err
	}
	// Validate all supplied roles before discarding unconsumed siblings.
	if raw, ok := selection["behavior"]; ok {
		local := value.Obj(raw)
		selection["behavior"] = value.Map{}
		if v, ok := local[role]; ok {
			selection["behavior"] = value.Map{role: v}
		}
	}
	if value.Equal(definition["behavior_assets_version"], 1) {
		assets, err := resolved.AssetDigests()
		if err != nil {
			return err
		}
		spec["behavior_assets"] = assets
	}
	spec["behavior_configuration"] = selection
	options["behavior"] = value.MustDigest(resolved.Prompt)
	task["instructions"] = resolved.Prompt + "\n\nOriginal additional instructions:\n" + value.String(task["instructions"])
	return nil
}

// taskDefinition builds the live assignment from original paths. Reopening
// never silently adopts a new repository instruction selection.
func (s *Store) taskDefinition(ctx context.Context, descriptor value.Map, reopen bool) (value.Map, error) {
	p, ok := ctx.Value(taskPolicyKey{}).(taskPolicy)
	if !ok {
		return nil, errors.New("managed preparation requires live task policy")
	}
	if err := taskDescriptorFields(descriptor); err != nil {
		return nil, err
	}
	original := value.Obj(descriptor["definition"])
	if original == nil || value.Obj(original["options"]) == nil {
		return nil, errors.New("explicit task definition required")
	}
	// Existing claims retain their original assignment for recovery. A new
	// preparation must use the contract that produced its candidate patch.
	if options := value.Obj(original["options"]); !reopen && options["prose_cleanup"] != nil && options["prose_contract"] != nil {
		live, err := proseContract()
		if err != nil {
			return nil, err
		}
		if !value.Equal(options["prose_contract"], live) {
			return nil, errors.New("prose contract changed, repeat candidate selection")
		}
	}
	base := ""
	if reopen {
		base = p.directory
	}
	if err := absoluteTaskPaths(original, base); err != nil {
		return nil, err
	}
	// Keep the retained descriptor in its original vocabulary. Bind new
	// guidance and behavior versions to the original definition below.
	retained := descriptor
	descriptor, err := CompatibleDescriptor(descriptor, "")
	if err != nil {
		return nil, err
	}
	d := value.Clone(descriptor["definition"]).(value.Map)
	for k := range d {
		switch k {
		case "behavior_assets_version":
			if !value.Equal(d[k], 1) {
				return nil, errors.New("unsupported behavior asset version")
			}
		case "skill_identity", "resources", "responsibility", "assigned_instructions", "instructions", "inputs", "options", "git", "governing_inputs_complete", "cacheable", "native_review", "instruction_policy", "behavior", "required", "checklist":
		default:
			return nil, errors.New("unsupported task definition field: " + k)
		}
	}
	var fields value.Map
	repo := value.String(s.Subject["repository"])
	switch taskKind(descriptor) {
	case "alternatives", "architecture":
		err = s.legacyDefinition(ctx, p.loader, repo, descriptor, d)
		if err == nil {
			original["git"] = value.Obj(descriptor["definition"])["git"]
			retained["dependencies"] = descriptor["dependencies"]
			if source := value.Obj(d["inputs"])["alternatives_current_pr"]; source != nil {
				paths := value.Obj(original["inputs"])
				if _, old := paths["architecture_current_pr"]; old {
					paths["architecture_current_pr"] = source
				}
				if _, old := paths["architecture_current_pr"]; !old || paths["alternatives_current_pr"] != nil {
					paths["alternatives_current_pr"] = source
				}
			}
		}
	case "assessed-alternatives":
		err = s.assessedDefinition(ctx, p.loader, repo, descriptor, d)
	case "hook", "finalizer":
		fields, err = processDefinition(p.loader, repo, descriptor, d)
	case "skill", "completion":
		fields, err = skillDefinition(p.loader, repo, descriptor, d)
		if err == nil {
			err = s.bindGoverning(ctx, descriptor, d)
		}
	}
	if err != nil {
		return nil, err
	}
	if !value.Text(d["assigned_instructions"]) || !value.Text(d["responsibility"]) {
		return nil, errors.New("task responsibility and assigned instructions required")
	}
	complete := false
	if v, exists := d["governing_inputs_complete"]; exists {
		complete, ok = v.(bool)
		if !ok {
			return nil, errors.New("governing inputs flag must be boolean")
		}
	}
	spec := value.Merge(s.Subject, value.Map{
		"task":         value.Map{"id": d["responsibility"], "instructions": d["assigned_instructions"]},
		"skill":        value.Map{"identity": d["skill_identity"], "resources": d["resources"]},
		"instructions": d["instructions"], "inputs": d["inputs"], "options": d["options"],
		"governing_inputs_complete": complete, "cacheable": complete && len(value.Obj(d["resources"])) > 0, "checklist": value.Map{},
	})
	for _, key := range []string{"cacheable", "git", "native_review", "instruction_policy", "required", "checklist"} {
		if raw, ok := d[key]; ok {
			spec[key] = raw
		}
	}
	for field, v := range fields {
		spec[field] = v
	}
	if !reopen && slices.Contains(config.Catalog(), config.CanonicalSkill(value.String(d["skill_identity"]))) {
		original["behavior_assets_version"] = 1
		d["behavior_assets_version"] = 1
	}
	if err := bindTaskBehavior(p.loader, spec, d); err != nil {
		return nil, err
	}
	if !reopen && spec["instruction_policy"] == nil {
		guidance, err := p.guidance(ctx, spec, value.String(s.Subject["repository"]))
		if err != nil {
			return nil, err
		}
		if guidance.Binding != nil {
			spec["instruction_policy"] = guidance.Binding
			original["instruction_policy"] = guidance.Binding
		}
	}
	if record, ok := descriptor["reassessment"]; ok {
		if !legacyDescriptor(descriptor) || alternativeOwner(descriptor) != fixOwner || value.Obj(record) == nil {
			return nil, errors.New("invalid managed reassessment")
		}
		value.Obj(spec["inputs"])[reassessmentOption] = value.Obj(value.Obj(record)["request"])["source"]
		value.Obj(spec["options"])[reassessmentOption] = record
	}
	return spec, nil
}

func (s *Store) PrepareTasks(ctx context.Context, request value.Map) (value.Map, error) {
	for name, raw := range request {
		switch name {
		case "tasks":
		case "reassessment":
			if len(value.Obj(raw)) != 3 || len(value.List(request["tasks"])) != 1 || request["ci_repair"] == true || request["ci_rerun"] == true {
				return nil, errors.New("reassess one rebuilt fix stage with review allowance")
			}
		case "run", "cycle", "head":
			if raw != nil && !value.Text(raw) {
				return nil, errors.New("invalid task execution identity")
			}
		case "recover":
			if value.Obj(raw) == nil {
				return nil, errors.New("recovery map required")
			}
		case "retry", "ci_repair", "ci_rerun":
			if _, ok := raw.(bool); !ok {
				return nil, errors.New("boolean execution flag required")
			}
		default:
			return nil, errors.New("unexpected preparation field: " + name)
		}
	}
	o := StartOptions{Run: value.String(request["run"]), Cycle: value.String(request["cycle"]), Retry: value.Bool(request["retry"]), CIRepair: value.Bool(request["ci_repair"]), CIRerun: value.Bool(request["ci_rerun"]), Head: value.String(request["head"])}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entries := value.Obj(m["entries"])
	if reply, ok, err := s.historicalPreparation(entries, request); ok || err != nil {
		return reply, err
	}
	prepared := map[string]preparedTask{}
	var captures []Capture
	var group string
	for _, raw := range value.List(request["tasks"]) {
		item := value.Obj(raw)
		if item == nil {
			return nil, errors.New("task descriptor required")
		}
		descriptor := value.Clone(item).(value.Map)
		key := value.String(item["key"])
		_, reopen := item["key"]
		if _, supplied := item["reassessment"]; supplied {
			return nil, errors.New("retained reassessment bindings cannot be supplied directly")
		}
		auth := value.Obj(request["reassessment"])
		if auth != nil && (reopen || !legacyDescriptor(item) || item["skill"] != fixOwner) {
			return nil, errors.New("reassessment requires a rebuilt initial fix descriptor")
		}
		if reopen {
			prior := value.Obj(value.Obj(entries[key])["managed"])
			if prior == nil {
				return nil, errors.New("original task definition unavailable")
			}
			descriptor = value.Clone(prior).(value.Map)
			for field, v := range item {
				if field == "key" {
					continue
				}
				if field == "user_choice" && len(item) == 2 {
					if err := answerAssessedChoice(descriptor, value.Obj(v)); err != nil {
						return nil, err
					}
					continue
				}
				git := value.Obj(value.Obj(descriptor["definition"])["git"])
				if field != "git" || git == nil || value.Obj(v) == nil {
					return nil, errors.New("saved task accepts only explicit Git pin updates")
				}
				for pin, ref := range value.Obj(v) {
					if pin != "target" && pin != "base" && pin != "head" || !value.Text(ref) {
						return nil, errors.New("unsupported saved Git pin")
					}
					git[pin] = ref
				}
			}
		}
		kind := taskKind(descriptor)
		if kind == "skill" {
			kind += "/" + value.String(descriptor["selection"])
		}
		if len(captures) > 0 && group != kind {
			return nil, errors.New("prepare one task kind and selection at a time")
		}
		group = kind
		if err := occurrenceOptions(descriptor, request, &o); err != nil {
			return nil, err
		}
		buildCtx := ctx
		if auth != nil {
			buildCtx = context.WithValue(ctx, rebuildingFix{}, true)
		}
		spec, err := s.taskDefinition(buildCtx, descriptor, reopen)
		if err != nil {
			return nil, err
		}
		if auth != nil {
			spec, err = s.PrepareReassessment(ctx, spec, auth)
			if err != nil {
				return nil, err
			}
			descriptor["reassessment"] = value.Obj(spec["options"])[reassessmentOption]
		}
		c, err := CaptureSpec(ctx, spec)
		if err != nil {
			return nil, err
		}
		if reopen && key != c.Key {
			return nil, errors.New("saved task identity changed")
		}
		native, err := NativeRequired(c.Components)
		if err != nil {
			return nil, err
		}
		if native && c.Components["native_review"] == nil {
			return nil, diagnostics.Bind(errors.New("native execution contract required"), "execution_contract_missing")
		}
		prepared[c.Key] = preparedTask{descriptor, spec, value.Obj(entries[c.Key])["managed"]}
		captures = append(captures, c)
	}
	return s.startBatch(ctx, captures, o, value.Obj(request["recover"]), prepared)
}

func (s *Store) savedTask(ctx context.Context, key string, entry value.Map) (value.Map, Capture, error) {
	descriptor := value.Obj(entry["managed"])
	if descriptor == nil {
		return nil, Capture{}, errors.New("task has no retained definition")
	}
	spec, err := s.taskDefinition(ctx, value.Clone(descriptor).(value.Map), true)
	if err != nil {
		return nil, Capture{}, err
	}
	c, err := CaptureSpec(ctx, spec)
	if err != nil {
		return nil, Capture{}, err
	}
	if descriptor["reassessment"] != nil {
		if _, err := s.validateReassessment(entry, c); err != nil {
			return nil, Capture{}, err
		}
	}
	if c.Key != key {
		return nil, Capture{}, errors.New("saved task identity changed")
	}
	return spec, c, nil
}

func (s *Store) SavedTaskSpec(ctx context.Context, key string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	spec, _, err := s.savedTask(ctx, key, value.Obj(value.Obj(m["entries"])[key]))
	return spec, err
}

// ResumeTasks is read-only. An unavailable definition or input blocks only
// its own row, leaving every other task and active claim visible.
func (s *Store) ResumeTasks(ctx context.Context, keys []any, run string, explain bool) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	status, err := s.statusFromManifest(m, run, true)
	if err != nil {
		return nil, err
	}
	entries := value.Obj(m["entries"])
	selected := map[string]bool{}
	for _, raw := range keys {
		key := value.String(raw)
		if !value.Text(key) || entries[key] == nil || selected[key] {
			return nil, errors.New("unknown or duplicate task key")
		}
		selected[key] = true
	}
	rows, unmanaged := []any{}, []any{}
	for _, raw := range value.List(status["tasks"]) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		summary := value.Obj(raw)
		key := value.String(summary["key"])
		if len(selected) > 0 && !selected[key] {
			continue
		}
		entry := value.Obj(entries[key])
		location := s.Manifest() + "#" + taskPointer([]string{"entries", key})
		if entry["managed"] == nil {
			summary["diagnostic"] = diagnostics.Condition("definition_required", location)
			summary["reason"] = "definition_required"
			unmanaged = append(unmanaged, summary)
			continue
		}
		spec, c, err := s.savedTask(ctx, key, entry)
		if err != nil {
			summary["diagnostic"] = diagnostics.Failure(err, location+"/managed")["diagnostic"]
			summary["reason"], summary["detail"], summary["reusable"], summary["coverage_complete"] = "refresh_required", err.Error(), false, false
			rows = append(rows, summary)
			continue
		}
		row := s.InspectTask(c, entry, explain)
		row["task"] = summary["task"]
		if git := spec["git"]; git != nil {
			row["git"] = git
		}
		if findings := value.List(row["findings"]); findings != nil {
			row["finding_count"] = len(findings)
			delete(row, "findings")
		}
		rows = append(rows, row)
	}
	status["tasks"], status["unmanaged"] = rows, unmanaged
	return status, nil
}

// A deliberate ordinary definition update can change the semantic checklist.
// Verify old evidence against the previous definition first. Any later failure
// discards the staged manifest, including this temporary removal.
func (s *Store) prepareDefinition(entry value.Map, setup preparedTask) error {
	previous := entry["managed"]
	if value.Equal(previous, setup.descriptor) {
		return nil
	}
	if !value.Equal(previous, setup.previous) {
		return errors.New("retained task definition changed during preparation")
	}
	if previous == nil {
		return nil
	}
	if taskKind(value.Obj(previous)) != taskKind(setup.descriptor) {
		return errors.New("cannot replace a specialized workflow assignment")
	}
	if entry["claim"] != nil {
		return errors.New("active claim requires the retained task definition")
	}
	if entry["checklist"] != nil {
		saved, err := s.Saved(entry)
		if err != nil {
			return err
		}
		if saved["status"] == "complete" {
			if _, err = s.taskChecks(entry, saved); err != nil {
				return err
			}
		}
	}
	delete(entry, "managed")
	return nil
}
