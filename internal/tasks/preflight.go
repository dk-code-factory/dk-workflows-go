package tasks

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var reviewLocation = regexp.MustCompile(`/(?:options/reviewers/[0-9]+|reviewers/[0-9]+/[0-9]+|alternatives|assessed-alternatives|assessment)$`)

func validateEfforts(raw any) error {
	if value.List(raw) == nil {
		return errors.New("reasoning efforts must be an array")
	}
	for _, item := range value.List(raw) {
		switch value.String(item) {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		default:
			return errors.New("invalid reasoning effort")
		}
	}
	return nil
}

func validateSupport(support value.Map) error {
	for k, v := range support {
		switch k {
		case "delegation":
			if _, ok := v.(bool); !ok {
				return errors.New("delegation must be boolean")
			}
		case "models":
			if value.Obj(v) == nil {
				return errors.New("models must map names to efforts")
			}
			for model, efforts := range value.Obj(v) {
				if !value.Text(model) || validateEfforts(efforts) != nil {
					return errors.New("invalid model or effort list")
				}
			}
		case "reasoning_efforts":
			if err := validateEfforts(v); err != nil {
				return err
			}
		case "native_evidence":
			if value.Obj(v) == nil {
				return errors.New("native evidence capabilities must be an object")
			}
			for name, flag := range value.Obj(v) {
				switch name {
				case "availability":
					if flag != "unknown" && flag != "available" && flag != "unavailable" {
						return errors.New("invalid evidence availability")
					}
				case "inventory_complete", "invocation_results", "child_results", "tool_observations":
					if _, ok := flag.(bool); !ok {
						return errors.New("expected boolean evidence capability")
					}
				default:
					return errors.New("unknown evidence capability")
				}
			}
		default:
			return errors.New("unknown native capability")
		}
	}
	return nil
}

func agentGap(agent, support value.Map) string {
	if agent == nil {
		return ""
	}
	if support["delegation"] != true {
		return "Native delegation support must be verified"
	}
	efforts := support["reasoning_efforts"]
	if model := value.String(agent["model"]); model != "" {
		efforts = value.Obj(support["models"])[model]
		if efforts == nil {
			return "Requested model is unavailable"
		}
	}
	if effort := value.String(agent["reasoning_effort"]); effort != "" && !slices.Contains(value.List(efforts), any(effort)) {
		return "Requested reasoning effort is unsupported"
	}
	return ""
}

func reviewGaps(location, skill string, contract, support value.Map) ([]string, error) {
	if contract == nil {
		_, name, _ := strings.Cut(skill, ":")
		if location == "reviewer" || reviewLocation.MatchString(location) || strings.HasPrefix(name, "code-review") {
			return []string{"resolved native review requirements"}, nil
		}
		return nil, nil
	}
	if err := NativeContract(contract); err != nil {
		return nil, err
	}
	if value.Int(contract["schema"]) == 2 && contract["required"] == false {
		return nil, nil
	}
	var gaps []string
	transport := value.Obj(support["native_evidence"])
	if support["delegation"] != true {
		gaps = append(gaps, "native delegation")
	}
	if transport["availability"] != "available" {
		gaps = append(gaps, "available native evidence transport")
	}
	needed := []string{"invocation_results"}
	if len(value.List(contract["passes"])) > 0 {
		needed = append(needed, "child_results")
	}
	if transport["tool_observations"] == true {
		needed = append(needed, "inventory_complete")
	}
	for _, name := range needed {
		if transport[name] != true {
			gaps = append(gaps, name)
		}
	}
	return gaps, nil
}

// InvocationPreflight checks a supplied host inventory without probing the
// host, reserving a claim or granting execution authority.
func InvocationPreflight(input value.Map) (value.Map, error) {
	for k := range input {
		switch k {
		case "calls", "available", "capabilities", "native_reviews":
		default:
			return nil, errors.New("unexpected preflight field")
		}
	}
	calls, available := value.List(input["calls"]), value.List(input["available"])
	support, reviews := value.Obj(input["capabilities"]), value.Obj(input["native_reviews"])
	if calls == nil || available == nil || support == nil && input["capabilities"] != nil || reviews == nil && input["native_reviews"] != nil {
		return nil, errors.New("calls and available arrays with optional capability and review maps required")
	}
	if err := validateSupport(support); err != nil {
		return nil, err
	}
	installed := map[string]bool{}
	for _, raw := range available {
		name, ok := raw.(string)
		if !ok {
			return nil, errors.New("available skills must be strings")
		}
		installed[name] = true
	}
	seen, missing := map[string]bool{}, []string{}
	resolved := value.Map{}
	agents, evidence, conditions := []any{}, []any{}, []any{}
	for _, raw := range calls {
		item := value.Obj(raw)
		loc := value.String(item["location"])
		if len(item) != 2 || !value.Text(loc) || seen[loc] {
			return nil, errors.New("unique call location and invocation required")
		}
		seen[loc] = true
		call, err := config.ParseInvocation(item["invocation"])
		if err != nil {
			return nil, fmt.Errorf("invocation at %s: %w", loc, err)
		}
		if call.Skill != "" {
			if installed[call.Skill] {
				resolved[call.Skill] = call.Skill
			} else {
				missing = append(missing, call.Skill)
			}
		}
		if reason := agentGap(call.Agent, support); reason != "" {
			agents = append(agents, value.Map{"location": loc, "agent": call.Agent, "reason": reason})
		}
		contract := value.Obj(reviews[loc])
		if _, ok := reviews[loc]; ok && contract == nil {
			return nil, errors.New("native contract must be an object")
		}
		gaps, err := reviewGaps(loc, call.Skill, contract, support)
		if err != nil {
			return nil, err
		}
		if len(gaps) > 0 {
			code := "execution_capability_missing"
			if contract == nil {
				code = "execution_contract_missing"
			}
			conditions = append(conditions, diagnostics.Condition(code, loc))
			evidence = append(evidence, value.Map{"location": loc, "skill": call.Skill, "missing": gaps, "reason": "Cannot establish review execution before launch: " + strings.Join(gaps, ", "), "supported_path": "Resolve the installed review contract and provide terminal results for each required invocation and child. Without tool observations, provide exact driver completion in child results."})
		}
	}
	for loc := range reviews {
		if !seen[loc] {
			return nil, errors.New("native review outside selected occurrences")
		}
	}
	slices.Sort(missing)
	for _, n := range []int{len(missing), len(agents)} {
		if n > 0 {
			conditions = append(conditions, diagnostics.Condition("execution_capability_missing"))
		}
	}
	result := value.Map{"ready": len(conditions) == 0, "missing_selected_skills": slices.Compact(missing), "ambiguous_selected_skills": value.Map{}, "resolved_skills": resolved, "unsupported_agents": agents, "unsupported_native_reviews": evidence}
	if len(conditions) > 0 {
		result["diagnostics"] = conditions
	}
	return result, nil
}
