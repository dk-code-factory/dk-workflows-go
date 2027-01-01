package config

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AssessmentOptions translates explicit owner overrides before applying
// the historical controller and current provider invocation, in that order.
func AssessmentOptions(provider string, owner value.Map, overrides ...value.Map) (value.Map, error) {
	provider = CanonicalSkill(provider)
	if provider != "dk-workflows:dk-issue-alternatives" && provider != "dk-workflows:dk-pr-alternatives" {
		return nil, errors.New("expected issue or PR alternatives provider")
	}
	normalized, err := AlternativeOwnerOptions(owner)
	if err != nil {
		return nil, err
	}
	local := value.Map{}
	policy := value.Obj(normalized["alternatives"])
	if scoring, ok := policy["scoring"]; ok {
		local["scoring"] = scoring
	}
	if selection, ok := policy["auto_pick"]; ok {
		local["selection"] = selection
	}
	for _, override := range overrides {
		if err := ValidateOptions(provider, override); err != nil {
			return nil, err
		}
		local = value.Merge(local, override)
	}
	return local, nil
}

// AssessmentPolicy selects only the inputs consumed at a particular stage.
// A new choice threshold cannot change a previously assessed rubric.
func AssessmentPolicy(stage string, options value.Map) value.Map {
	policy := value.Map{}
	switch stage {
	case "assessment", "inventory", "comparison":
		for _, field := range []string{"assessment_prompt", "evaluation_prompt", "scoring"} {
			policy[field] = value.Clone(options[field])
		}
	case "selection":
		policy["selection"] = value.Clone(options["selection"])
	}
	return policy
}
