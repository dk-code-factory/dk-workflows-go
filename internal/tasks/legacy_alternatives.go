package tasks

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Only PrepareTasks can opt into rebuilding. The resulting capture still
// requires a sourced authorization before locked admission.
type rebuildingFix struct{}

func legacyDescriptor(item value.Map) bool { return alternativeKind(item) == "alternatives" }

func (s *Store) legacyDefinition(ctx context.Context, loader config.Loader, repo string, item, d value.Map) error {
	owner, stage := alternativeOwner(item), value.String(item["stage"])
	if s.Subject["pr"] == nil || owner != reviewOwner && owner != fixOwner || value.Obj(d["git"]) == nil || d["governing_inputs_complete"] != true || value.Obj(d["native_review"]) == nil {
		return errors.New("whole-problem review needs a PR owner, pinned Git and complete native assignment")
	}
	if item["dependencies"] == nil {
		item["dependencies"] = value.Map{}
	}
	deps := value.Obj(item["dependencies"])
	if deps == nil {
		return errors.New("labeled alternatives dependencies required")
	}
	loaded, err := loader.Effective(owner, repo, value.String(item["upstream"]), value.Obj(item["options"]))
	if err != nil {
		return err
	}
	policy := value.Obj(loaded.Options["alternatives"])
	if policy["enabled"] != true {
		return errors.New("alternatives disabled")
	}
	expected := owner
	if stage == "assessment" || stage == "comparison" {
		expected = legacyReviewer(policy)
	}
	if config.CanonicalSkill(value.String(d["skill_identity"])) != expected {
		return errors.New("wrong whole-problem reviewer")
	}
	scoped := value.Map{}
	switch stage {
	case "comparison":
		scoped["scoring"] = legacyScoring(policy)
	case "selection":
		scoped["auto_pick"] = policy["auto_pick"]
	case "impact", "verification":
		if owner == fixOwner {
			return errors.New("fix plan cannot submit impact or rejection")
		}
	case "assessment", "alignment":
	default:
		return errors.New("unknown whole-problem stage")
	}
	inputs, options := value.Obj(d["inputs"]), value.Obj(d["options"])
	for _, name := range []string{"alternatives", "architecture", "assessed_alternatives", "alternatives_reassessment", "hook_phase", "cycle_hook"} {
		if options[name] != nil {
			return errors.New("reserved alternatives options")
		}
	}
	for name := range inputs {
		if strings.HasPrefix(name, "alternatives_") && name != "alternatives_current_pr" || strings.HasPrefix(name, "architecture_") {
			return errors.New("reserved alternatives input")
		}
	}
	assigned := value.Map{"stage": stage, "dependencies": deps, "policy": scoped}
	options["alternatives"], options["process_limits"] = assigned, loaded.Options["limits"]
	d["responsibility"] = "alternatives-" + stage + "-review"
	if owner == fixOwner {
		assigned["owner"] = owner
		d["responsibility"] = "alternatives-" + stage + "-fix-review"
	}
	d["assigned_instructions"] = strings.TrimSpace("Return stage evidence and explicit completion. Treat the original plan as design context only.\n" + value.String(d["assigned_instructions"]))
	d["behavior"] = value.Merge(value.Obj(d["behavior"]), value.Map{"skill": owner, "role": "alternatives-" + stage, "upstream": item["upstream"]})
	if item["options"] != nil {
		value.Obj(d["behavior"])["options"] = item["options"]
	}
	m, err := s.Read()
	if err != nil {
		return err
	}
	entries := value.Obj(m["entries"])
	if owner == fixOwner {
		for _, raw := range entries {
			entry := value.Obj(raw)
			m := value.Obj(entry["managed"])
			if ctx.Value(rebuildingFix{}) == true && m["stage"] == stage {
				continue
			}
			if legacyDescriptor(m) && alternativeOwner(m) == owner && entry["result"] != nil && !FixStageMatches(value.String(m["stage"]), value.Obj(entry["components"]), policy) {
				return errors.New("initial fix alternatives settings changed; explicit reassessment required")
			}
		}
	}
	for label, key := range deps {
		entry := value.Obj(entries[value.String(key)])
		record, err := s.historicalAlternative(entry)
		if err != nil {
			return err
		}
		inputs["alternatives_"+label] = record["reference"]
		if stage == "selection" && label == "comparison" {
			prior := legacyOptions(value.Obj(entry["components"]))
			assigned["comparison_scoring"] = value.Obj(prior["policy"])["scoring"]
		}
	}
	git := value.Obj(d["git"])
	git["head_sensitive"] = true
	if stage != "impact" && deps["impact"] == nil {
		entry, err := initialAlternativeEntry(entries, owner, stage)
		if err != nil {
			return err
		}
		if entry != nil {
			managed := value.Obj(entry["managed"])
			if err := pinReviewMetadata(entry, inputs); err != nil {
				return err
			}
			prior := value.Obj(value.Obj(managed["definition"])["git"])
			if key := value.String(entry["key"]); key != "" && entry["claim"] == nil && entry["result"] != nil {
				saved, err := s.Saved(entry)
				if err != nil {
					return err
				}
				pins := value.Obj(value.Obj(saved["provenance"])["commits"])
				if len(pins) != 3 {
					return errors.New("missing original alternatives Git revisions")
				}
				prior = value.Merge(prior, pins)
			}
			for _, k := range []string{"head", "base", "target", "checkout"} {
				git[k] = prior[k]
			}
		}
	}
	for _, pin := range []string{"head", "base", "target"} {
		if !value.Text(git[pin]) {
			return errors.New("missing initial Git pin")
		}
		raw, err := Git(ctx, value.String(git["checkout"]), "rev-parse", "--verify", "--end-of-options", value.String(git[pin])+"^{commit}")
		if err != nil {
			return err
		}
		git[pin] = strings.TrimSpace(string(raw))
	}
	value.Obj(item["definition"])["git"] = value.Clone(git)
	return nil
}

func legacyOptions(components value.Map) value.Map {
	options := value.Obj(components["options"])
	if assigned := value.Obj(options["alternatives"]); assigned != nil {
		return assigned
	}
	return value.Obj(options["architecture"])
}

func (s *Store) legacyReports(ctx context.Context, entries, item value.Map, c Capture) (value.Map, error) {
	reports := value.Map{}
	deps := value.Obj(item["dependencies"])
	for name, key := range deps {
		entry := value.Obj(entries[value.String(key)])
		managed := value.Obj(entry["managed"])
		if !legacyDescriptor(managed) || managed["stage"] != name || alternativeOwner(managed) != alternativeOwner(item) {
			return nil, errors.New("wrong alternatives dependency owner or stage")
		}
		record, err := s.historicalAlternative(entry)
		if err != nil {
			return nil, err
		}
		resource, err := ResourceContext(ctx, value.String(record["reference"]))
		if err != nil || !value.Equal(resource, value.Obj(c.Components["inputs"])["alternatives_"+name]) || !value.Text(record["native_handle"]) {
			return nil, errors.New("original alternatives dependency changed")
		}
		reports[name] = record["report"]
	}
	return reports, nil
}

func (s *Store) admitLegacy(ctx context.Context, entries, item value.Map, c Capture) error {
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return errors.New("alternatives controller required")
	}
	required, err := NativeRequired(c.Components)
	if err != nil || !required || !c.Cacheable || c.TaskContract["required"] != true {
		return errors.New("complete native assignment and mandatory checklist required")
	}
	owner := alternativeOwner(item)
	if item["stage"] != "impact" && value.Obj(item["dependencies"])["impact"] == nil {
		entry, err := initialAlternativeEntry(entries, owner, value.String(item["stage"]))
		if err != nil {
			return err
		}
		if err := checkReviewMetadata(entry, c); err != nil {
			return err
		}
	}
	for key, raw := range entries {
		other := value.Obj(value.Obj(raw)["managed"])
		if legacyDescriptor(other) && alternativeOwner(other) == owner && other["stage"] == item["stage"] && key != c.Key {
			return errors.New("original alternatives stage identity changed")
		}
	}
	route := alternativeRoute(entries, owner, nil, true)
	if route != nil && (route["owner"] != owner || route["kind"] != "alternatives") {
		return errors.New("resume the retained alternatives chain")
	}
	if entry := value.Obj(entries[c.Key]); entry != nil {
		if record := reassessmentRecord(c.Components); record != nil {
			prior := value.Obj(entry["managed"])
			if owner != fixOwner || !legacyDescriptor(prior) || alternativeOwner(prior) != owner || prior["stage"] != item["stage"] || !value.Equal(record, item["reassessment"]) {
				return errors.New("wrong initial fix reassessment")
			}
			if _, err := s.validateReassessment(entry, c); err != nil {
				return err
			}
		} else if !value.Equal(entry["managed"], item) || !value.Equal(entry["components"], c.Components) {
			return errors.New("original alternatives assignment changed")
		}
	}
	if _, err := s.legacyReports(ctx, entries, item, c); err != nil {
		return err
	}
	return controller.AdmitLegacy(ctx, s, item, c)
}

// Reopen the stage against its original inputs. A new independent
// verification inherits alignment evidence, including the original PR text.
func initialAlternativeEntry(entries value.Map, owner, stage string) (value.Map, error) {
	byStage := map[string]value.Map{}
	for _, raw := range entries {
		entry := value.Obj(raw)
		item := value.Obj(entry["managed"])
		if !legacyDescriptor(item) || alternativeOwner(item) != owner {
			continue
		}
		name := value.String(item["stage"])
		if byStage[name] != nil {
			return nil, errors.New("ambiguous original alternatives stage")
		}
		byStage[name] = entry
	}
	if byStage[stage] != nil {
		return byStage[stage], nil
	}
	if stage == "verification" && byStage["alignment"] != nil {
		return byStage["alignment"], nil
	}
	return byStage["assessment"], nil
}

func pinReviewMetadata(entry, inputs value.Map) error {
	def := value.Obj(value.Obj(entry["managed"])["definition"])
	paths := value.Obj(def["inputs"])
	captures := value.Obj(value.Obj(entry["components"])["inputs"])
	var source string
	for _, key := range []string{"alternatives_current_pr", "architecture_current_pr"} {
		path, present := paths[key]
		if !present && captures[key] == nil {
			continue
		}
		if !value.Text(path) || source != "" && source != path {
			return errors.New("ambiguous original PR metadata")
		}
		source = value.String(path)
		if value.Obj(captures[key])["kind"] != "file" {
			return errors.New("missing original PR metadata capture")
		}
	}
	if source != "" {
		inputs["alternatives_current_pr"] = source
	}
	return nil
}

// Compare the actual captured file at admission, after resource traversal.
func checkReviewMetadata(entry value.Map, c Capture) error {
	prior := value.Obj(value.Obj(entry["components"])["inputs"])
	current := value.Obj(c.Components["inputs"])["alternatives_current_pr"]
	for _, key := range []string{"alternatives_current_pr", "architecture_current_pr"} {
		if previous := prior[key]; previous != nil && !value.Equal(previous, current) {
			return errors.New("original review metadata changed or unavailable")
		}
	}
	return nil
}

func legacyReviewer(policy value.Map) string {
	reviewer := config.CanonicalSkill(value.String(policy["review_skill"]))
	switch reviewer {
	case "dk-workflows:dk-pr-alternatives", "dk-workflows:dk-issue-alternatives":
		return "dk-workflows:dk-alternatives-review"
	}
	return reviewer
}

func legacyScoring(policy value.Map) value.Map {
	scoring := value.Obj(policy["scoring"])
	pinned := value.Map{"profile": scoring["profile"]}
	switch scoring["profile"] {
	case "auto":
		pinned["profile_selection_prompt"] = scoring["profile_selection_prompt"]
	case "custom":
		pinned["custom_prompt"] = scoring["custom_prompt"]
	}
	return pinned
}

// FixStageMatches compares only the options consumed by this stage.
func FixStageMatches(stage string, components, policy value.Map) bool {
	original := value.Obj(legacyOptions(components)["policy"])
	switch stage {
	case "assessment", "comparison":
		if config.CanonicalSkill(value.String(value.Obj(components["skill"])["identity"])) != legacyReviewer(policy) {
			return false
		}
		return stage == "assessment" || value.Equal(original["scoring"], legacyScoring(policy))
	case "selection":
		return value.Equal(original["auto_pick"], policy["auto_pick"])
	}
	return true
}
