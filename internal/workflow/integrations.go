package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const integrationEvidenceKey = "integration_sources"

type integrationUse struct {
	Role  string                   `json:"role"`
	Proof integrations.Observation `json:"proof"`
}

type integrationContextKey struct{}
type integrationPinsKey struct{}

func (e *Engine) integrationRun(ctx context.Context) (context.Context, error) {
	if e.Lifecycle == nil || ctx.Value(integrationPinsKey{}) != nil {
		return ctx, nil
	}
	flag := &atomic.Bool{}
	if err := e.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		_, exists := m["go_integration_requirements"]
		flag.Store(exists)
		return nil
	}); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, integrationPinsKey{}, flag), nil
}

func mergeIntegrationUses(a, b []integrationUse) []integrationUse {
	if len(b) == 0 {
		return a
	}
	next := append([]integrationUse{}, a...)
	for _, use := range b {
		exists := false
		for _, old := range next {
			if old == use {
				exists = true
				break
			}
		}
		if !exists {
			next = append(next, use)
		}
	}
	return next
}

func integrationContext(ctx context.Context, use []integrationUse) context.Context {
	if len(use) == 0 {
		return ctx
	}
	inherited, _ := ctx.Value(integrationContextKey{}).([]integrationUse)
	return context.WithValue(ctx, integrationContextKey{}, mergeIntegrationUses(inherited, use))
}

func decodeIntegrationUses(raw any) ([]integrationUse, error) {
	var uses []integrationUse
	if raw != nil {
		if err := policies.Decode(raw, &uses); err != nil {
			return nil, errors.New("original integration evidence is invalid")
		}
	}
	return uses, nil
}

func integrateOutcomes(ctx context.Context, outcomes []Outcome) context.Context {
	for _, out := range outcomes {
		if outcomeSatisfied(out) {
			ctx = integrationContext(ctx, out.Integrations)
		}
	}
	return ctx
}

func (e *Engine) bindIntegrations(ctx context.Context, request Request) (context.Context, Request, error) {
	inherited, _ := ctx.Value(integrationContextKey{}).([]integrationUse)
	reqs := request.Invocation.Integrations
	if len(reqs) == 0 && len(inherited) == 0 {
		return ctx, request, nil
	}
	if e.Integrations == nil {
		return ctx, request, errors.New("integration preflight unavailable")
	}
	if err := config.ValidateIntegrationRequirements(reqs); err != nil {
		return ctx, request, err
	}
	request.integrationBroker = e.Integrations
	request.integrationUses = inherited
	request.integrationOwn = nil
	if len(reqs) > 0 {
		resolved, err := ResolveRole(request)
		if err != nil {
			return ctx, request, err
		}
		reviewCount := 0
		hasDocumentation := false
		for _, requirement := range reqs {
			hasDocumentation = hasDocumentation || requirement.Provider == integrations.DocumentationProvider
		}
		for _, requirement := range reqs {
			if requirement.Operation == integrations.ReviewOperation {
				if hasDocumentation {
					return ctx, request, errors.New("documentation reads require a Go-brokered worker; the external review protocol has no scoped documentation tool")
				}
				if e.isController(request) || isComposite(request.Invocation.Skill) || resolved.Role != "reviewer" {
					return ctx, request, errors.New("registered review transport requires a reviewer leaf")
				}
				reviewCount++
				if reviewCount != 1 || len(request.Invocation.Behavior) != 0 || request.BehaviorRole != "" {
					return ctx, request, errors.New("reviewer leaf requires a single registered capability with pinned behavior")
				}
				if _, managed := e.Worker.(*ManagedWorker); !managed {
					return ctx, request, errors.New("external review requires retained managed work")
				}
			}
			proof, err := e.Integrations.Observe(ctx, requirement, resolved.Role)
			if err != nil {
				return ctx, request, err
			}
			if requirement.Operation == integrations.ReviewOperation {
				settings, err := e.Config.Effective(request.Invocation.Skill, e.Repository, e.Upstream, request.Invocation.Options)
				if err != nil {
					return ctx, request, err
				}
				contract, err := e.Integrations.ReviewContract(ctx, proof, resolved.Role, request.Invocation.Skill,
					value.String(request.Invocation.Agent["model"]), config.ReasoningEffort(request.Invocation.Agent), settings.Options)
				if err != nil {
					return ctx, request, err
				}
				if err := validateExternalReviewContract(contract); err != nil {
					return ctx, request, err
				}
			}
			request.integrationOwn = append(request.integrationOwn, integrationUse{Role: resolved.Role, Proof: proof})
		}
	}
	request.integrationUses = mergeIntegrationUses(request.integrationUses, request.integrationOwn)
	if err := checkIntegrationProofs(ctx, e.Integrations, inherited); err != nil {
		return ctx, request, err
	}
	return integrationContext(ctx, request.integrationOwn), request, nil
}

func checkIntegrationProofs(ctx context.Context, adapter *integrations.Broker, uses []integrationUse) error {
	if len(uses) == 0 {
		return nil
	}
	if adapter == nil {
		return errors.New("integration access cannot be revalidated")
	}
	for _, use := range uses {
		if _, err := adapter.ReadCurrent(ctx, use.Proof, use.Role); err != nil {
			return err
		}
	}
	return nil
}

func changedIntegrationEvidenceOnly(prior, current value.Map) bool {
	previous := value.Obj(prior["consumed"])
	before, after := value.String(previous["integration_evidence"]), value.String(current["integration_evidence"])
	return prior["state"] == "succeeded" && before != "" && after != "" && before != after &&
		value.Equal(value.Merge(previous, value.Map{"integration_evidence": after}), current)
}

func blockedIntegration(id string, err error) Outcome {
	status := "needs-refresh"
	var access *integrations.AccessError
	if errors.As(err, &access) {
		status = string(access.Status)
	}
	report := value.Map{"complete": false, "integration_status": status}
	if access != nil && access.Requirement.Provider == integrations.DocumentationProvider {
		report["documentation"] = value.Map{"status": "incomplete", "requirement": access.Requirement}
	}
	return Outcome{ID: id, State: "blocked", Error: err.Error(), Report: report}
}

func integrationTools(request Request) []agents.Tool {
	var tools []agents.Tool
	for n, use := range request.integrationOwn {
		proof := use.Proof
		if proof.Requirement.Operation == integrations.ReviewOperation {
			continue
		}
		schema := value.Map{"type": "object", "additionalProperties": false}
		description := fmt.Sprintf("Read untrusted %s source %s for the registered %s operation.", proof.Requirement.Provider, proof.Requirement.Scope, proof.Requirement.Operation)
		if proof.Requirement.Provider == integrations.DocumentationProvider {
			schema["properties"] = value.Map{"offset": value.Map{"type": "integer", "minimum": 0}}
			description += " Read the first page with {}, then use next_offset as offset to read more of the same source."
		}
		tools = append(tools, agents.Tool{
			Name:        fmt.Sprintf("read_%s_source_%d", proof.Requirement.Provider, n+1),
			Description: description,
			InputSchema: schema,
			Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
				m, err := value.Object(raw)
				if err != nil || m == nil {
					return nil, errors.New("registered source read requires a JSON object")
				}
				if proof.Requirement.Provider != integrations.DocumentationProvider && len(m) != 0 {
					return nil, errors.New("registered source read accepts an empty object only")
				}
				if request.integrationBroker == nil || use.Role != request.Role {
					return nil, errors.New("registered source is not authorized for this worker role")
				}
				if err := checkDevelopmentStop(ctx, request); err != nil {
					return nil, err
				}
				var data value.Map
				if proof.Requirement.Provider == integrations.DocumentationProvider {
					raw, page := m["offset"]
					offset := value.Int(raw)
					if len(m) > 1 || len(m) == 1 && (!page || !value.Equal(raw, offset) || offset < 0) {
						return nil, errors.New("documentation read accepts only its assigned byte offset")
					}
					data, err = request.integrationBroker.ReadDocumentation(ctx, proof, use.Role, offset)
				} else {
					data, err = request.integrationBroker.ReadCurrent(ctx, proof, use.Role)
				}
				if err != nil {
					return nil, err
				}
				return data, nil
			},
		})
	}
	return tools
}

func (e *Engine) integrationChildID(parent Request, call config.Invocation, index int) string {
	if index < len(parent.reviewerSlots) {
		return parent.reviewerSlots[index]
	}
	id := parent.ID + "/" + strconv.Itoa(index)
	if stable := parent.reviewerIDs[reviewerAssignmentKey(call, parent.Binding)]; parent.ReviewerPhase != "" && stable != "" {
		return stable
	}
	return id
}

func (e *Engine) pinIntegrationGroup(ctx context.Context, parent Request, groups [][]config.Invocation) (map[string]error, error) {
	ids := map[string][]config.IntegrationRequirement{}
	index := 0
	for _, group := range groups {
		for _, call := range group {
			ids[e.integrationChildID(parent, call, index)] = call.Integrations
			index++
		}
	}
	if parent.ReviewerPhase == "" && parent.reviewerSlots == nil {
		return e.pinIntegrationSlots(ctx, ids, parent.ID)
	}
	return e.pinIntegrationSlots(ctx, ids)
}

// A changed retained plan is a workflow error even through optional stages.
// A failure to read an unchanged integration remains local to its consumer.
type integrationPinError struct{ error }

func (e *integrationPinError) Unwrap() error { return e.error }

func optionalTask(call config.Invocation, err error) bool {
	var pin *integrationPinError
	return !call.Required && !errors.As(err, &pin)
}

// A slot keeps its original obligations even if it was blocked before its
// first claim. The checkpoint records only typed selectors, never remote state
// or credentials. Existing workflows with no requirements need no extra state.
func (e *Engine) pinIntegrationSlots(ctx context.Context, slots map[string][]config.IntegrationRequirement, directParents ...string) (map[string]error, error) {
	failures := map[string]error{}
	if e.Lifecycle == nil {
		return failures, nil
	}
	flag, _ := ctx.Value(integrationPinsKey{}).(*atomic.Bool)
	hasPins := flag == nil || flag.Load()
	if !hasPins {
		for _, reqs := range slots {
			hasPins = hasPins || len(reqs) > 0
		}
	}
	if !hasPins {
		return failures, nil
	}
	err := e.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		rows := value.Obj(control["go_integration_requirements"])
		if _, present := control["go_integration_requirements"]; present && rows == nil {
			return errors.New("retained integration requirement routing is invalid")
		}
		if rows == nil {
			rows = value.Map{}
		}
		for _, parent := range directParents {
			for id := range rows {
				tail, direct := strings.CutPrefix(id, parent+"/")
				if slot, err := strconv.Atoi(tail); direct && err == nil && slot >= 0 && strconv.Itoa(slot) == tail {
					if _, selected := slots[id]; !selected {
						failures[id] = errors.New("retained task with integration requirements is missing from the current plan")
					}
				}
			}
		}
		for id, requirements := range slots {
			if err := config.ValidateIntegrationRequirements(requirements); err != nil {
				failures[id] = err
				continue
			}
			var canonical any
			if len(requirements) > 0 {
				canonical = value.Clone(requirements)
			}
			if previous, ok := rows[id]; ok {
				pin := value.Obj(previous)
				if len(pin) != 2 || pin["digest"] != value.MustDigest(pin["requirements"]) || !value.Equal(pin["requirements"], canonical) {
					failures[id] = errors.New("retained integration requirements changed; restore the original task requirements")
				}
				continue
			}
			if len(requirements) > 0 {
				rows[id] = value.Map{"requirements": canonical, "digest": value.MustDigest(canonical)}
			}
		}
		if len(rows) > 0 {
			control["go_integration_requirements"] = rows
			if flag != nil {
				flag.Store(true)
			}
		}
		return nil
	})
	for id, failure := range failures {
		failures[id] = &integrationPinError{failure}
	}
	return failures, err
}

func (e *Engine) pinIntegrationSlot(ctx context.Context, request Request) error {
	failures, err := e.pinIntegrationSlots(ctx, map[string][]config.IntegrationRequirement{request.ID: request.Invocation.Integrations})
	return errors.Join(err, failures[request.ID])
}
