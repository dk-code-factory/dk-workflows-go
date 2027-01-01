package config

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func renamed(m value.Map, old, new string) error {
	if v, ok := m[old]; ok {
		if current, exists := m[new]; exists && !value.Equal(current, v) {
			return errors.New("conflicting legacy configuration names: " + old + " and " + new)
		}
		m[new] = v
		delete(m, old)
	}
	return nil
}
func normalizedOptions(skill string, options value.Map) (value.Map, error) {
	if options == nil {
		return value.Map{}, nil
	}
	result := value.Clone(options).(value.Map)
	if skill != "dk-workflows:dk-pr-fix" && skill != "dk-workflows:dk-pr-review" {
		return result, nil
	}
	if e := renamed(result, "architecture", "alternatives"); e != nil {
		return nil, e
	}
	if alternatives := value.Obj(result["alternatives"]); alternatives != nil {
		if s, ok := alternatives["review_skill"].(string); ok {
			alternatives["review_skill"] = CanonicalSkill(s)
		}
	}
	if permissions := value.Obj(result["permissions"]); permissions != nil {
		if e := renamed(permissions, "edit_architecture_decisions", "edit_alternatives_decisions"); e != nil {
			return nil, e
		}
	}
	return result, nil
}
func conflictingMerge(left, right, chosen value.Map) (value.Map, error) {
	result := value.Clone(left).(value.Map)
	for k, v := range right {
		old, exists := result[k]
		if exists && value.Obj(old) != nil && value.Obj(v) != nil {
			merged, e := conflictingMerge(value.Obj(old), value.Obj(v), value.Obj(chosen[k]))
			if e != nil {
				return nil, e
			}
			result[k] = merged
			continue
		}
		if _, explicit := chosen[k]; exists && !value.Equal(old, v) && !explicit {
			return nil, errors.New("alternatives configuration conflict in legacy settings: " + k)
		}
		result[k] = value.Clone(v)
	}
	return result, nil
}
func alternativesSettings(defaults value.Map, skill string) (value.Map, error) {
	explicit := value.Obj(value.Obj(defaults[skill])["options"])
	shared := value.Obj(value.Obj(defaults["dk-workflows:dk-pr-assessment"])["options"])
	owner := "dk-workflows:dk-pr-review"
	if skill == "dk-workflows:dk-issue-alternatives" {
		owner = "dk-workflows:dk-pr-fix"
	}
	old := value.Obj(value.Obj(value.Obj(defaults[owner])["options"])["alternatives"])
	workflow := value.Map{}
	if scoring, ok := old["scoring"]; ok {
		workflow["scoring"] = scoring
	}
	if selection, ok := old["auto_pick"]; ok {
		workflow["selection"] = selection
	}
	if shared == nil {
		shared = value.Map{}
	}
	merged, e := conflictingMerge(shared, workflow, explicit)
	if e != nil {
		return nil, e
	}
	return value.Merge(merged, explicit), nil
}
func unique(items []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}
	return result
}
func checkSemanticOptions(skill string, m value.Map) error {
	scoring := value.Obj(m["scoring"])
	if skill == "dk-workflows:dk-pr-fix" || skill == "dk-workflows:dk-pr-review" {
		scoring = value.Obj(value.Obj(m["alternatives"])["scoring"])
		// Validate even a disabled reviewer. A later enablement may inherit
		// the reviewer from a different scope without restating its options.
		reviewer, err := ParseInvocation(value.Obj(m["simplification"])["reviewer"])
		if err != nil {
			return err
		}
		if reviewer.Skill == "" || reviewer.Role != "" && reviewer.Role != "reviewer" {
			return errors.New("simplification requires a fully qualified reviewer skill")
		}
	}
	if scoring["profile"] == "custom" && !value.Text(scoring["custom_prompt"]) {
		return errors.New("custom alternatives scoring requires custom_prompt")
	}
	if skill == "dk-workflows:dk-pr-iter" {
		seen := map[string]bool{}
		for _, raw := range value.List(m["personal_accounts"]) {
			account := value.Obj(raw)
			account["host"] = strings.ToLower(value.String(account["host"]))
			key := value.MustDigest([]any{account["host"], value.Int(account["id"])})
			if seen[key] {
				return errors.New("personal accounts must be unique per host/account")
			}
			seen[key] = true
		}
	}
	return nil
}

// AlternativeOwnerOptions normalizes the shared historical PR review and
// fix option names before the consuming owner validates its settings.
func AlternativeOwnerOptions(options value.Map) (value.Map, error) {
	return normalizedOptions("dk-workflows:dk-pr-review", options)
}
