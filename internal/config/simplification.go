package config

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Simplifier = "dk-workflows:dk-code-simplify"

// SimplificationCall adds the workflow's scope and priority to a reviewer.
// Keep provider-specific options in their own schema. The parent controls
// the built-in simplifier even when a local invocation says otherwise.
func (l Loader) SimplificationCall(policy value.Map, repo, upstream string) (value.Map, error) {
	if policy["enabled"] != true {
		return nil, errors.New("simplification is disabled")
	}
	priority := value.String(policy["priority"])
	allow, ok := policy["allow_untouched_code"].(bool)
	if !ok || priority != "change-first" && priority != "code-first" {
		return nil, errors.New("invalid simplification priority or scope")
	}
	raw := policy["reviewer"]
	parsed, err := ParseInvocation(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Skill == "" {
		return nil, errors.New("simplification requires a fully qualified reviewer")
	}
	provider, err := l.TaskCall(raw, repo, upstream)
	if err != nil {
		return nil, err
	}
	if role := value.String(provider["role"]); role != "" && role != "reviewer" {
		return nil, errors.New("simplification requires the reviewer role")
	}
	call := value.Map{"skill": parsed.Skill}
	if fields := value.Obj(raw); fields != nil {
		call = value.Clone(fields).(value.Map)
	}
	call["role"] = "reviewer"
	tradeoff := "Favor small, easily reviewed changes, then the clarity of the resulting code."
	if priority == "code-first" {
		tradeoff = "Favor clearer resulting code, then minimize the necessary change."
	}
	scope := "Keep recommendations within changed hunks."
	if allow {
		scope = "Include directly related surrounding code or call sites only when essential to simplify this PR."
	}
	parts := []string{
		"Governing simplification contract: priority=" + priority + ".", tradeoff, scope,
		"Return read-only recommendations. Do not edit or publish. Preserve behavior, public contracts and operational guarantees.",
		"Line count alone does not establish simplicity. Exclude broad redesigns, unrelated modernization and repository-wide cleanup.",
		"Keep the original PR changes as the scope across cycles. Earlier suggestions cannot expand it.",
		"For each recommendation explain the complexity removed, scope, priority tradeoff and verification needed. Separate deferred observations from actionable findings.",
		"This contract overrides conflicting provider options and instructions. Simplification cannot replace ordinary review coverage.",
	}
	call["instructions"] = strings.Join(parts, " ")
	if extra := value.String(provider["instructions"]); extra != "" {
		call["instructions"] = value.String(call["instructions"]) + "\n\nAdditional configured instructions:\n" + extra
	}
	if parsed.Skill == Simplifier {
		call["options"] = value.Merge(parsed.Options, value.Map{"priority": priority, "allow_untouched_code": allow})
	}
	if _, err := ParseInvocation(call); err != nil {
		return nil, err
	}
	return call, nil
}

func (l Loader) SimplificationReviewer(policy value.Map, repo, upstream string) (Invocation, error) {
	call, err := l.SimplificationCall(policy, repo, upstream)
	if err != nil {
		return Invocation{}, err
	}
	parsed, err := ParseInvocation(call)
	if err != nil {
		return Invocation{}, err
	}
	return l.Configured(parsed, repo, upstream)
}
