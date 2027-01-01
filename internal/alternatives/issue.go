package alternatives

import (
	"context"
	"errors"
	"fmt"
	"os"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const issueSkill = "dk-workflows:dk-issue-alternatives"

// Policy resolves historical controller settings before provider overrides.
func Policy(loader config.Loader, repo, upstream string, input value.Map) (value.Map, error) {
	provider := issueSkill
	if skill, ok := input["skill"]; ok {
		provider = config.CanonicalSkill(value.String(skill))
	}
	for _, key := range []string{"options", "policy_options", "alternatives_options"} {
		if raw, exists := input[key]; exists && value.Obj(raw) == nil {
			return nil, fmt.Errorf("%s must be an object", key)
		}
	}
	owner := value.Obj(input["options"])
	if owner != nil {
		skill := fixOwner
		if provider == "dk-workflows:dk-pr-alternatives" {
			skill = reviewOwner
		}
		if err := config.ValidateOptions(skill, owner); err != nil {
			return nil, err
		}
	}
	var overrides []value.Map
	for _, key := range []string{"policy_options", "alternatives_options"} {
		if local := value.Obj(input[key]); local != nil {
			overrides = append(overrides, local)
		}
	}
	local, err := config.AssessmentOptions(provider, owner, overrides...)
	if err != nil {
		return nil, err
	}
	settings, err := loader.Effective(provider, repo, upstream, local)
	if err != nil {
		return nil, err
	}
	scoring := value.Obj(settings.Options["scoring"])
	if scoring["profile"] == "custom" && !text(scoring["custom_prompt"]) {
		return nil, errors.New("custom assessment scoring requires custom_prompt")
	}
	return settings.Options, nil
}

// EvaluateIssue verifies the supplied reports in memory without creating
// tasks, accepting evidence for a later run or authorizing implementation.
func EvaluateIssue(ctx context.Context, loader config.Loader, repo, upstream, directory, target string, input value.Map) (value.Map, error) {
	if _, ok := input["skill"]; ok {
		return nil, errors.New("issue evaluation uses the issue alternatives skill")
	}
	policy, err := Policy(loader, repo, upstream, input)
	if err != nil {
		return nil, err
	}
	pin, err := gitstate.Resolve(ctx, directory, target, "commit")
	if err != nil {
		return nil, err
	}
	comparison := value.Obj(input["comparison"])
	compared, err := AssessedComparison(comparison, value.Obj(input["assessment"]), value.String(comparison["rubric"]), pin, false)
	if err != nil {
		return nil, err
	}
	selection := value.Obj(input["selection"])
	rules := value.Obj(policy["selection"])
	choice, err := AssessedSelection(compared, rules, selection)
	if err != nil {
		return nil, err
	}
	if !value.Equal(selection["choice"], choice) {
		return nil, errors.New("issue selection disagrees with policy")
	}
	if err := Evidence(selection); err != nil {
		return nil, err
	}
	if selection["mode"] == "manual" {
		path := value.String(selection["user_source"])
		cited := false
		for _, ref := range value.List(selection["evidence"]) {
			if ref == path {
				cited = true
			}
		}
		info, err := os.Stat(path)
		if !cited || err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("manual selection requires its cited source file")
		}
		source, err := os.ReadFile(path)
		if err != nil || !utf8.Valid(source) || !text(string(source)) {
			return nil, errors.New("original manual selection source required")
		}
	}
	if choice != nil {
		if err := selectionReasons(selection, compared, choice); err != nil {
			return nil, err
		}
	}
	return value.Map{"comparison": compared, "choice": choice, "can_prompt": rules["mode"] != "automatic"}, nil
}
