package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func policyContext(request Request) policies.Context {
	c := policies.Context{Task: request.ID, Root: request.policyRoot, Origins: append([]string{}, request.policyOrigins...)}
	if request.Role == "implementation" || request.Role == "coding" {
		c.Mode = "implementation"
	} else if request.Role == "reviewer" {
		c.Mode = "review"
	}
	if paths := sourcePaths(request); paths != nil {
		c.Paths = append([]string{}, (*paths)...)
	}
	return c
}
func (e *Engine) checkDecisionPolicies(ctx context.Context, request Request) error {
	return e.checkPolicies(ctx, request, true, nil)
}
func (e *Engine) checkDecisionPolicyAdmission(ctx context.Context, request Request) error {
	return e.checkPolicies(ctx, request, false, nil)
}
func (e *Engine) checkPolicies(ctx context.Context, request Request, clarify bool, selected *[]policies.Clarification) error {
	if err := e.checkDevelopmentPolicies(ctx, request, clarify, nil); err != nil {
		return err
	}
	return e.checkPolicyProfile(ctx, request, clarify, selected, policies.Resolver{Locations: e.Config.Locations, Repository: e.Repository, Upstream: e.Upstream, Directory: e.PolicyDirectory})
}

func (e *Engine) checkPolicyProfile(ctx context.Context, request Request, clarify bool, selected *[]policies.Clarification, resolver policies.Resolver) error {
	if request.DecisionPolicies == nil {
		return nil
	}
	// Composite envelopes do not consume source scope; scoped policies apply at
	// their actual leaves. A whole-workflow stop still prevents all new work.
	if isComposite(request.Invocation.Skill) {
		if err := request.DecisionPolicies.Validate(); err != nil {
			return err
		}
		for _, b := range request.DecisionPolicies.Bindings {
			if b.Policy.StopWorkflow {
				return errors.New("explicit whole-workflow stop prevents new work")
			}
		}
		return nil
	}

	if !e.isController(request) {
		var err error
		request, err = ResolveRole(request)
		if err != nil {
			return err
		}
	}
	c := policyContext(request)
	evidence := value.Map{}
	if clarify {
		bound, err := bindStageInputs(request)
		if err != nil {
			return err
		}
		assignment, err := e.policyAssignment(bound)
		if err != nil {
			return err
		}
		inputs := value.Merge(bound.Inputs, value.Map{})
		for _, key := range []string{"previous", "tasks", "run_start", "review_context", "repository_decisions"} {
			delete(inputs, key)
		}
		evidence = value.Map{"inputs": inputs, "assignment": assignment, "semantic_dependencies": policyDependencyEvidence(bound)}
	}
	if e.PolicyDirectory != "" {
		if paths := sourcePaths(request); paths != nil {
			selected, err := tasks.CaptureSelectedSources(ctx, e.PolicyDirectory, *paths, nil)
			if err != nil {
				return err
			}
			c.Paths = append(append([]string{}, selected.Files...), selected.Missing...)
			for _, route := range selected.Routes {
				if path := value.String(route); path != "" {
					c.Paths = append(c.Paths, path)
				}
			}
			evidence["sources"] = selected
		} else {
			resources, err := tasks.ContinuationResourceContext(ctx, e.PolicyDirectory)
			if err != nil {
				return err
			}
			evidence["sources"] = resources
		}
	}
	c.Evidence = value.MustDigest(evidence)
	if !clarify {
		return policies.CheckAdmission(ctx, e.Lifecycle, request.DecisionPolicies, resolver, c)
	}
	clarifications, err := policies.ResolveClarifications(ctx, e.Lifecycle, request.DecisionPolicies, resolver, c)
	if err == nil && selected != nil {
		*selected = clarifications
	}
	return err
}

// Composite admission must share the aggregate-checkpoint classification.
func isComposite(skill string) bool {
	switch config.CanonicalSkill(skill) {
	case "dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review", "dk-workflows:dk-pr-reviewers-run", "dk-workflows:dk-pr-iter":
		return true
	}
	return false
}
func appendPolicyOrigins(origins []string, additional ...string) []string {
	result := append([]string{}, origins...)
	for _, origin := range additional {
		found := false
		for _, known := range result {
			found = found || known == origin
		}
		if !found {
			result = append(result, origin)
		}
	}
	return result
}
func policyChildOrigins(parent Request, index int) []string {
	origins := []string{fmt.Sprintf("%s/%d", parent.ID, index)}
	for _, origin := range parent.policyOrigins {
		origins = appendPolicyOrigins(origins, fmt.Sprintf("%s/%d", origin, index))
	}
	return origins
}
func policyWriteContext(request Request, paths []string) policies.Context {
	c := policyContext(request)
	c.Mode = "implementation"
	c.Paths = paths
	return c
}

// Semantic equivalence excludes instance IDs, scheduling and derived transport.
// Effective options/behavior remain governing evidence even for custom workers.
func (e *Engine) policyAssignment(request Request) (value.Map, error) {
	options := request.Invocation.Options
	behavior := value.Map{}
	if request.Invocation.Skill != "" {
		selected, err := e.Config.Effective(request.Invocation.Skill, e.Repository, e.Upstream, request.Invocation.Options)
		if err != nil {
			return nil, err
		}
		options = selected.Options
		for _, known := range config.Catalog() {
			if known == config.CanonicalSkill(request.Invocation.Skill) {
				// Go controllers have no upstream semantic prompt directory.
				// Their concrete invocation/options remain in this assignment;
				// unknown prompt overrides cannot manufacture controller behavior.
				if known == config.DevelopSkill || known == config.ValidationSkill {
					if len(request.Invocation.Behavior) > 0 || request.BehaviorRole != "" && request.BehaviorRole != "default" {
						return nil, errors.New("native controller has no semantic behavior override")
					}
					break
				}
				selectedBehavior, err := e.Config.Behavior(request.Invocation.Skill, request.BehaviorRole, e.Repository, e.Upstream, request.Invocation.Behavior, request.Invocation.Options)
				if err != nil {
					return nil, err
				}
				behavior = value.Map{"role": selectedBehavior.Role, "fingerprint": selectedBehavior.Fingerprint}
				break
			}
		}
	}
	return value.Map{"skill": request.Invocation.Skill, "instructions": request.Invocation.Instructions, "options": options, "role": request.Role, "behavior_role": request.BehaviorRole, "behavior": behavior, "local_behavior": request.Invocation.Behavior, "repository_decisions": request.Inputs["repository_decisions"], "contract": request.Contract}, nil
}

// Remove only engine envelope transport. Semantic reports remain substantive,
// including native extension fields that happen to look like task metadata.
func policyDependencyEvidence(request Request) value.Map {
	result := value.Map{}
	for _, key := range []string{"previous", "tasks", "run_start", "review_context"} {
		raw, exists := request.Inputs[key]
		if !exists {
			continue
		}
		if !request.hasControllerEvidence(key) {
			result[key] = raw
			continue
		}
		semantic := []any{}
		for _, item := range value.List(raw) {
			entry := value.Obj(item)
			if entry == nil {
				semantic = append(semantic, item)
				continue
			}
			report := entry["report"]
			failure := value.String(entry["error"])
			if (report == nil || value.Equal(report, value.Map{})) && failure == "" {
				continue
			}
			semantic = append(semantic, value.Map{"report": report, "error": failure})
		}
		if len(semantic) > 0 {
			result[key] = semantic
		}
	}
	return result
}

// Private delivery proof binds the controller's selected meaning to the exact
// prepared assignment. It is neither serialized nor part of its own question
// evidence; transport IDs and native completion checklists do not alter scope.
func policyDeliveryDigest(request Request) string {
	return value.MustDigest(value.Map{"profile": request.DecisionPolicies, "clarifications": request.policyClarifications, "development_authority": request.development.payload(), "development_clarifications": request.developmentClarifications, "invocation": request.Invocation, "inputs": request.Inputs, "role": request.Role, "behavior_role": request.BehaviorRole, "contract": request.Contract, "binding": request.Binding})
}

func (r *Runtime) policyResolver() policies.Resolver {
	upstream := ""
	if r.Engine != nil {
		upstream = r.Engine.Upstream
	}
	return policies.Resolver{Locations: r.Locations, Repository: r.Repository, Upstream: upstream, Directory: r.Directory}
}
