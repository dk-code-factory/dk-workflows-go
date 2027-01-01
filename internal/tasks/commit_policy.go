package tasks

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const policyOwner = "dk-workflows:dk-commit-split"

var policyPin = regexp.MustCompile("^[a-fA-F0-9]{40}([a-fA-F0-9]{24})?$")

// CommitPolicy captures advisory assignments. Only the managed workflow can
// associate a provider response with an original native execution receipt.
type CommitPolicy struct {
	Loader                              config.Loader
	Directory, Repository, PR, Upstream string
	Options                             value.Map
}

func (p CommitPolicy) definition(raw value.Map) (value.Map, error) {
	if raw == nil {
		return nil, errors.New("commit policy definition required")
	}
	d := value.Clone(raw).(value.Map)
	for key := range d {
		switch key {
		case "skill_identity", "resources", "assigned_instructions", "instructions", "inputs", "options", "git", "governing_inputs_complete", "cacheable", "native_review":
		default:
			return nil, fmt.Errorf("unexpected commit policy field %s", key)
		}
	}
	for _, key := range []string{"inputs", "instructions", "options"} {
		if _, ok := d[key]; !ok {
			d[key] = value.Map{}
		}
		if value.Obj(d[key]) == nil {
			return nil, fmt.Errorf("commit policy %s must be an object", key)
		}
	}
	resources := value.Obj(d["resources"])
	if len(resources) == 0 || d["governing_inputs_complete"] != true || !value.Text(d["assigned_instructions"]) {
		return nil, errors.New("resolved resources, assigned instructions and complete governing inputs required")
	}
	for _, key := range []string{"invocation_schema", "invocation_contract"} {
		if _, ok := resources[key]; ok {
			return nil, errors.New("reserved invocation resource")
		}
	}
	if _, ok := value.Obj(d["instructions"])["commit_policy_configuration"]; ok {
		return nil, errors.New("reserved policy configuration instruction")
	}
	git := value.Obj(d["git"])
	if git["history"] != true || git["head_sensitive"] != true {
		return nil, errors.New("commit policy requires head-sensitive history")
	}
	for _, key := range []string{"target", "base", "head"} {
		if !policyPin.MatchString(value.String(git[key])) {
			return nil, fmt.Errorf("full immutable Git %s required", key)
		}
	}
	if err := absoluteTaskPaths(d, p.Directory); err != nil {
		return nil, err
	}
	return d, nil
}

func (p CommitPolicy) Spec(ctx context.Context, definition value.Map) (value.Map, error) {
	subject, err := Identity(p.Repository, p.PR)
	if err != nil {
		return nil, err
	}
	repo := value.String(subject["repository"])
	d, err := p.definition(definition)
	if err != nil {
		return nil, err
	}
	original := value.Clone(d)
	effective, err := p.Loader.Effective(policyOwner, repo, p.Upstream, p.Options)
	if err != nil {
		return nil, err
	}
	policy := effective.Options["policy"]
	source := effective.Provenance["policy"]
	selected := value.Map{"value": policy, "source": source}
	if filepath.IsAbs(source) {
		selected["file"] = source
		value.Obj(d["instructions"])["commit_policy_configuration"] = source
	}
	raw := policy
	if _, literal := value.Obj(policy)["prompt"]; literal || policy == nil {
		raw = value.Map{"skill": policyOwner}
		if p.Options != nil {
			value.Obj(raw)["options"] = p.Options
		}
	}
	configured, err := p.Loader.TaskCall(raw, repo, p.Upstream)
	if err != nil {
		return nil, err
	}
	expected := value.String(configured["skill"])
	if expected == "" {
		expected = policyOwner
	}
	if config.CanonicalSkill(value.String(d["skill_identity"])) != config.CanonicalSkill(expected) {
		return nil, errors.New("definition must identify the selected commit policy skill")
	}
	call := narrowTaskCall(configured, "default")
	var upstream any
	if p.Upstream != "" {
		upstream = p.Upstream
	}
	schema, err := workflows.Assets.ReadFile("upstream/schemas/invocation.schema.json")
	if err != nil {
		return nil, err
	}
	options := value.Map{"commit_policy": selected, "execution": d["options"], "invocation": call, "invocation_schema": value.Hash(schema), "invocation_contract": Contract}
	if p.Options != nil {
		options["commit_policy_options"] = p.Options
	}
	binding, err := skillOptions(p.Loader, repo, upstream, call, options)
	if err != nil {
		return nil, err
	}
	mergeTaskInstructions(d, call)
	occurrenceBehavior(d, call, "default", upstream)
	d["behavior_assets_version"] = 1
	spec := value.Merge(subject, value.Map{
		"task":    value.Map{"id": "commit-policy", "instructions": d["assigned_instructions"]},
		"skill":   value.Map{"identity": d["skill_identity"], "resources": d["resources"]},
		"options": options, "inputs": d["inputs"], "instructions": d["instructions"],
		"git": d["git"], "governing_inputs_complete": true, "policy_definition": original,
	})
	if binding != nil {
		binding["call"] = raw
		spec["skill_options_configuration"] = binding
	}
	for _, key := range []string{"cacheable", "native_review"} {
		if v, ok := d[key]; ok {
			spec[key] = v
		}
	}
	if err := bindTaskBehavior(p.Loader, spec, d); err != nil {
		return nil, err
	}
	ctx = WithTaskPolicy(ctx, p.Loader, p.Directory)
	guidance, err := p.Loader.TaskGuidance(ctx, value.String(value.Obj(d["git"])["checkout"]), repo)
	if err != nil {
		return nil, err
	}
	if guidance.Binding != nil {
		spec["instruction_policy"] = guidance.Binding
	}
	captured, err := CaptureSpec(ctx, spec)
	if err != nil {
		return nil, err
	}
	spec["policy_fingerprint"] = captured.Fingerprint
	return spec, nil
}

func policyResult(spec, report value.Map) (value.Map, error) {
	selected := value.Obj(value.Obj(spec["options"])["commit_policy"])
	policy := selected["value"]
	prompt, literal := value.Obj(policy)["prompt"]
	if policy == nil || literal {
		if report != nil {
			return nil, errors.New("default and literal policies reject provider reports")
		}
	} else {
		blockers, exists := report["blockers"]
		if report["complete"] != true || value.List(report["findings"]) == nil || exists && (value.List(blockers) == nil || len(value.List(blockers)) > 0) || !value.Text(report["policy_prompt"]) {
			return nil, errors.New("completed policy report with findings, prompt and no blockers required")
		}
		prompt = report["policy_prompt"]
	}
	var evidence any
	if report != nil {
		evidence = report
	}
	return value.Map{"schema_version": 1, "configuration": selected, "spec": spec, "fingerprint": spec["policy_fingerprint"], "policy_prompt": prompt, "report": evidence}, nil
}

func (p CommitPolicy) Handoff(ctx context.Context, spec, report value.Map) (value.Map, error) {
	subject, err := Identity(p.Repository, p.PR)
	if err != nil || spec["repository"] != subject["repository"] || spec["pr"] != subject["pr"] {
		return nil, errors.New("commit policy subject mismatch")
	}
	if p.Options == nil {
		p.Options = value.Obj(value.Obj(spec["options"])["commit_policy_options"])
	}
	fresh, err := p.Spec(ctx, value.Obj(spec["policy_definition"]))
	if err != nil {
		return nil, err
	}
	if !value.Equal(fresh, spec) {
		return nil, errors.New("stale commit policy spec")
	}
	return policyResult(fresh, report)
}

func (p CommitPolicy) Verify(ctx context.Context, definition, supplied value.Map) (value.Map, error) {
	spec, err := p.Spec(ctx, definition)
	if err != nil {
		return nil, err
	}
	current, err := policyResult(spec, value.Obj(supplied["report"]))
	if err != nil {
		return nil, err
	}
	if !value.Equal(current, supplied) {
		return nil, errors.New("stale commit policy handoff")
	}
	return current, nil
}
