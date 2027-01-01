package tasks

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AssessedController supplies the semantic gate without coupling the task
// store to the review workflow or to its GitHub client.
type AssessedController interface {
	AdmitLegacy(context.Context, *Store, value.Map, Capture) error
	GoverningImpact(context.Context, *Store, value.Map, value.Map) (value.Map, error)
	GoverningRejection(context.Context, *Store, string) (value.Map, error)
	Governing(context.Context, *Store, string, value.Map) (value.Map, error)
	Plan(context.Context, string, value.Map) (value.Map, error)
	SelectionScores(Capture, value.Map) (value.Map, error)
	Validate(context.Context, value.Map, Capture, value.Map, value.Map) error
}
type assessedControllerKey struct{}

func WithAssessedController(ctx context.Context, controller AssessedController) context.Context {
	return context.WithValue(ctx, assessedControllerKey{}, controller)
}

func (s *Store) assessedDefinition(ctx context.Context, loader config.Loader, repo string, item, d value.Map) error {
	owner, stage, decision := value.String(item["skill"]), value.String(item["stage"]), value.String(item["decision"])
	task, provider, err := AssessedIdentity(owner, stage, decision)
	if err != nil {
		return err
	}
	if s.Subject["pr"] == nil || d["skill_identity"] != provider || value.Obj(d["git"]) == nil || value.Obj(d["native_review"]) == nil || d["governing_inputs_complete"] != true || d["cacheable"] == false {
		return errors.New("assessed task requires its PR provider, pinned Git, complete inputs and native execution contract")
	}
	if item["decision"] != nil && !value.Text(item["decision"]) {
		return errors.New("invalid decision ID")
	}
	upstream := value.String(item["upstream"])
	options := value.Obj(item["options"])
	workflow, err := loader.Effective(owner, repo, upstream, options)
	if err != nil {
		return err
	}
	if value.Obj(workflow.Options["alternatives"])["enabled"] != true {
		return errors.New("alternatives disabled")
	}
	var overrides []value.Map
	for _, name := range []string{"policy_options", "alternatives_options"} {
		if raw, ok := item[name]; ok {
			override := value.Obj(raw)
			if override == nil {
				return errors.New("invalid alternatives options")
			}
			overrides = append(overrides, override)
		}
	}
	local, err := config.AssessmentOptions(provider, options, overrides...)
	if err != nil {
		return err
	}
	resolved, err := loader.Effective(provider, repo, upstream, local)
	if err != nil {
		return err
	}
	policy := config.AssessmentPolicy(stage, resolved.Options)
	assignedOwner := owner
	if stage == "assessment" {
		assignedOwner = "assessment-controller"
	}
	value.Obj(d["git"])["head_sensitive"] = true
	execution := value.Obj(d["options"])
	for _, reserved := range []string{"alternatives", "architecture", "assessed_alternatives", "hook_phase", "cycle_hook", "alternatives_reassessment"} {
		if _, ok := execution[reserved]; ok {
			return errors.New("reserved alternatives execution field")
		}
	}
	execution["assessed_alternatives"] = value.Map{"stage": stage, "decision": item["decision"], "owner": assignedOwner, "policy": policy}
	if answer, ok := item["answer"]; ok {
		value.Obj(execution["assessed_alternatives"])["answer"] = answer
	}
	execution["process_limits"] = workflow.Options["limits"]
	d["behavior"] = value.Merge(value.Obj(d["behavior"]), value.Map{"skill": provider, "role": stage, "options": local, "upstream": item["upstream"]})
	d["responsibility"] = task
	if !value.Text(d["assigned_instructions"]) {
		d["assigned_instructions"] = "Return the required stage evidence and explicit completion."
	}
	m, err := s.Read()
	if err != nil {
		return err
	}
	inputs := value.Obj(d["inputs"])
	for name := range inputs {
		if strings.HasPrefix(name, "assessed_") {
			return errors.New("assessed dependencies are controller-owned")
		}
		if name == assessedRequest {
			if stage == "assessment" {
				return errors.New("direct comparison must reuse the shared assessment")
			}
			request, err := requestArtifact(ctx, value.String(inputs[name]), owner, value.Obj(m["entries"]))
			if err != nil {
				return err
			}
			value.Obj(execution["assessed_alternatives"])["request"] = request
		}
		if name == "alternatives_reassessment" || name == "architecture_request" {
			return errors.New("explicit requests require dedicated reassessment")
		}
	}
	if stage == "alignment" && !value.Text(inputs["alternatives_current_pr"]) {
		return errors.New("alignment requires PR metadata")
	}
	paths, err := s.assessedPaths(ctx, item, value.Obj(m["entries"]))
	if err != nil {
		return err
	}
	for name, path := range paths {
		inputs[name] = path
	}
	return nil
}

func (s *Store) admitAssessed(ctx context.Context, entries value.Map, c Capture, item value.Map) error {
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return errors.New("assessed alternatives controller required")
	}
	native, err := NativeRequired(c.Components)
	if err != nil || !native || !c.Cacheable || (c.TaskContract["required"] != true && c.assessed == nil) {
		return errors.New("assessed stage requires native execution and mandatory checklist")
	}
	entry := value.Obj(entries[c.Key])
	owner := value.String(item["skill"])
	request := assessmentRequest(c.Components)
	var snapshot value.Map
	if request != nil {
		live, liveErr := requestArtifact(ctx, value.String(request["path"]), alternativeOwner(item), entries)
		if liveErr != nil || !value.Equal(live, request) || !value.Equal(request["resource"], value.Obj(c.Components["inputs"])[assessedRequest]) {
			return errors.New("direct alternatives request changed before admission")
		}
		snapshot, err = s.requestedStages(ctx, owner, entries, request)
	} else {
		snapshot, err = s.assessedStages(owner, entries)
	}
	if err != nil {
		return err
	}
	if entry != nil && (!value.Equal(entry["managed"], item) || !value.Equal(entry["components"], c.Components)) {
		previous := assessmentRequest(value.Obj(entry["components"]))
		if request == nil || previous["id"] == request["id"] {
			if err := s.pendingChoice(entry, item, c); err != nil {
				return err
			}
		} else if alternativeKind(value.Obj(entry["managed"])) != "assessed-alternatives" || entry["claim"] != nil || entry["invalidated"] != nil {
			return errors.New("recover original assessed stage before reassessment")
		}
	}
	stages := value.Obj(snapshot["stages"])
	label := value.String(item["stage"])
	if value.Text(item["decision"]) {
		label += ":" + value.String(item["decision"])
	}
	if request != nil && stages[label] != nil && !capturedRequest(value.Obj(entry["components"]), request) {
		return errors.New("inventory request cannot repeat an unchanged decision")
	}
	delete(stages, label)
	if snapshot["owner"] != owner {
		return errors.New("resume the retained alternatives owner")
	}
	plan, err := controller.Plan(ctx, owner, stages)
	if err != nil {
		return err
	}
	next := value.Obj(plan["next_task"])
	if plan["outcome"] != "review_required" || next["stage"] != item["stage"] || !value.Equal(next["decision"], item["decision"]) || !value.Equal(next["dependencies"], item["dependencies"]) {
		return errors.New("stage differs from the next required alternatives assignment")
	}
	if item["stage"] == "alignment" {
		path := value.String(value.Obj(value.Obj(item["definition"])["inputs"])["alternatives_current_pr"])
		data, err := os.ReadFile(path)
		if err != nil || value.Hash(data) != value.Obj(value.Obj(c.Components["inputs"])["alternatives_current_pr"])["sha256"] {
			return errors.New("alignment metadata changed")
		}
		metadata, err := value.Object(data)
		if _, ok := metadata["body"].(string); err != nil || !ok || metadata["headRefOid"] != value.Obj(c.Provenance["commits"])["head"] {
			return errors.New("alignment requires captured PR body and head")
		}
	}
	if err := s.checkAssessedAnswer(entries, item, c); err != nil {
		return err
	}
	return s.assessedDependencies(ctx, entries, c, item, nil)
}

func (s *Store) assessedDependencies(ctx context.Context, entries value.Map, c Capture, item, reports value.Map) error {
	paths, err := s.assessedPaths(ctx, item, entries)
	if err != nil {
		return err
	}
	for name, path := range paths {
		resource, err := ResourceContext(ctx, value.String(path))
		if err != nil || !value.Equal(resource, value.Obj(c.Components["inputs"])[name]) {
			return errors.New("assessed prerequisite changed")
		}
	}
	for name, key := range value.Obj(item["dependencies"]) {
		record, err := s.historicalAlternative(value.Obj(entries[value.String(key)]))
		if err != nil {
			return err
		}
		inherited := assessmentRequest(c.Components)["scope"] == "inventory" && (strings.HasPrefix(name, "selection_") || name == "comparison" && item["stage"] == "selection")
		previous := value.Obj(value.Obj(entries[value.String(key)])["components"])
		current := assessmentRequest(c.Components)
		if name != "assessment" && !inherited && !value.Equal(assessmentRequest(previous), current) && !capturedRequest(previous, current) {
			return errors.New("alternatives invocation changed across stages")
		}
		if name != "assessment" && value.Obj(record["commits"])["target"] != value.Obj(c.Provenance["commits"])["target"] {
			return errors.New("assessed prerequisite target changed")
		}
		if reports != nil {
			reports[name] = record["report"]
		}
	}
	return nil
}

func (s *Store) validateAssessed(ctx context.Context, entries, entry value.Map, c Capture, report value.Map, evidence []byte) error {
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return errors.New("assessed alternatives controller required")
	}
	item := value.Obj(entry["managed"])
	if request := assessmentRequest(c.Components); request != nil {
		live, err := requestArtifact(ctx, value.String(request["path"]), alternativeOwner(item), entries)
		if err != nil || !value.Equal(request, live) {
			return errors.New("direct request changed during execution")
		}
	}
	reports, err := s.alternativeReports(ctx, entries, item, c)
	if err != nil {
		return err
	}
	if item["stage"] == "verification" {
		key := value.String(value.Obj(item["dependencies"])["alignment"])
		original, err := s.historicalAlternative(value.Obj(entries[key]))
		if err != nil {
			return err
		}
		proof, err := value.Object(evidence)
		if err != nil || original["native_handle"] == value.Obj(proof["invocation"])["handle"] || !value.Equal(original["commits"], c.Provenance["commits"]) {
			return errors.New("mismatch verification requires independent execution at the original Git revisions")
		}
	}
	return controller.Validate(ctx, item, c, reports, report)
}

func (s *Store) alternativeReports(ctx context.Context, entries, item value.Map, c Capture) (value.Map, error) {
	if legacyDescriptor(item) {
		return s.legacyReports(ctx, entries, item, c)
	}
	reports := value.Map{}
	if err := s.assessedDependencies(ctx, entries, c, item, reports); err != nil {
		return nil, err
	}
	return reports, nil
}
