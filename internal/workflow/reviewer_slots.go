package workflow

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const requiredReviewerSlots = "go_required_reviewers"

func (e *Engine) pinRequiredReviewers(ctx context.Context, owner, phase string, scheduled map[string]map[string]string,
	required map[string]map[string]bool) ([]string, map[string]bool, error) {
	if e.Lifecycle == nil {
		return nil, nil, nil
	}
	var missing []string
	var blocked map[string]bool
	err := e.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		record, err := requiredReviewerRecord(control)
		if err != nil {
			return err
		}
		for boundary, selected := range required {
			absent, replaced, err := reconcileReviewerSlots(record, owner+"/"+boundary, scheduled[boundary], selected)
			if err != nil {
				return err
			}
			if boundary == phase || phase == "" && boundary != "each_cycle" {
				missing = append(missing, absent...)
				blocked = replaced
			}
		}
		if len(record) > 0 {
			control[requiredReviewerSlots] = record
		}
		return nil
	})
	sort.Strings(missing)
	return missing, blocked, err
}

func requiredReviewerRecord(control value.Map) (value.Map, error) {
	record := value.Obj(control[requiredReviewerSlots])
	if record == nil {
		if control[requiredReviewerSlots] != nil {
			return nil, errors.New("retained required reviewer routing is damaged")
		}
		record = value.Map{}
	}
	return record, nil
}

// The primary IDs remain positional on the first admission. Reuse restores the
// original slot of an unchanged assignment even if another slot disappears.
func reconcileReviewerSlots(record value.Map, scope string, slots map[string]string, selected map[string]bool) ([]string, map[string]bool, error) {
	original := value.Obj(record[scope])
	if original == nil {
		if record[scope] != nil {
			return nil, nil, errors.New("retained required reviewer slots are damaged")
		}
		original = value.Map{}
	}
	var missing []string
	blocked := map[string]bool{}
	priorSlots := map[string]string{}
	for id, assignment := range original {
		identity := value.String(assignment)
		if !value.Text(identity) || priorSlots[identity] != "" {
			return nil, nil, errors.New("retained required reviewer assignment is damaged")
		}
		priorSlots[identity] = id
		if !selected[identity] {
			missing = append(missing, id)
		}
	}
	for identity, id := range slots {
		if prior := priorSlots[identity]; prior != "" && selected[identity] {
			slots[identity] = prior
		} else if original[id] != nil {
			blocked[identity] = true
			slots[identity] = ""
			if selected[identity] && selected[value.String(original[id])] {
				missing = append(missing, id+"/selection/"+identity)
			}
		}
	}
	for identity, id := range slots {
		if id != "" && selected[identity] && original[id] == nil {
			original[id] = identity
		}
	}
	if len(original) > 0 {
		record[scope] = original
	}
	return missing, blocked, nil
}

type reviewerSlotPlan struct {
	keys     []string
	ids      map[string]string
	required map[string]bool
}

func collectReviewerSlots(owner, phase string, binding *StageBinding, groups [][]config.Invocation) reviewerSlotPlan {
	slots := reviewerSlotPlan{ids: map[string]string{}, required: map[string]bool{}}
	occurrences, seen := map[string]int{}, map[string]bool{}
	for _, group := range groups {
		for _, call := range group {
			if !matchesReviewerPhase(call, phase) {
				continue
			}
			digest := reviewerAssignmentKey(call, binding)
			if phase != "each_cycle" && seen[digest] {
				continue
			}
			seen[digest] = true
			key := fmt.Sprintf("%s-%d", digest, occurrences[digest])
			occurrences[digest]++
			slots.ids[key] = fmt.Sprintf("%s/%d", owner, len(slots.keys))
			slots.keys = append(slots.keys, key)
			if call.Required {
				slots.required[key] = true
			}
		}
	}
	return slots
}

func matchesReviewerPhase(call config.Invocation, phase string) bool {
	schedule := call.Schedule
	if schedule == "" {
		schedule = "each_cycle"
	}
	return schedule == phase || schedule == "both" && (phase == "start" || phase == "end")
}

// Pin ordinary obligations before an earlier phase can block. The plan also
// checks stages that disappear or become optional and can no longer check
// their own retained slots.
func (e *Engine) pinPlanOrdinaryReviewers(ctx context.Context, request Request, plan [][]config.Invocation) ([]Outcome, map[string]bool, error) {
	if e.Lifecycle == nil {
		return nil, nil, nil
	}
	stages := map[string]reviewerSlotPlan{}
	index := 0
	for _, group := range plan {
		for _, call := range group {
			owner := fmt.Sprintf("%s/%d", request.ID, index)
			index++
			if call.Skill != "dk-workflows:dk-pr-reviewers-run" || !call.Required {
				continue
			}
			binding := request.Binding
			if raw, ok := value.Obj(request.Inputs["task_bindings"])[owner]; ok {
				var err error
				binding, err = parseStageBinding(raw)
				if err != nil {
					return nil, nil, err
				}
			}
			groups, _, err := e.Config.Plan(call.Skill, "reviewers", e.Repository, e.Upstream, call.Options)
			if err != nil {
				return nil, nil, err
			}
			stages[owner] = collectReviewerSlots(owner, "each_cycle", binding, groups)
		}
	}
	var missing []string
	omitted := map[string]bool{}
	err := e.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		record, err := requiredReviewerRecord(control)
		if err != nil {
			return err
		}
		for scope, raw := range record {
			owner, ordinary := strings.CutSuffix(scope, "/each_cycle")
			tail, direct := strings.CutPrefix(owner, request.ID+"/")
			if n, err := strconv.Atoi(tail); !ordinary || !direct || err != nil || n < 0 || strconv.Itoa(n) != tail {
				continue
			}
			if _, selected := stages[owner]; !selected {
				if value.Obj(raw) == nil {
					return errors.New("retained required reviewer slots are damaged")
				}
				omitted[owner] = true
				for id := range value.Obj(raw) {
					missing = append(missing, id)
				}
			}
		}
		for owner, slots := range stages {
			scope := owner + "/each_cycle"
			if record[scope] == nil {
				if _, _, err := reconcileReviewerSlots(record, scope, slots.ids, slots.required); err != nil {
					return err
				}
			}
		}
		if len(record) > 0 {
			control[requiredReviewerSlots] = record
		}
		return nil
	})
	sort.Strings(missing)
	return missingReviewerOutcomes(missing), omitted, err
}

func missingReviewerOutcomes(ids []string) []Outcome {
	var missing []Outcome
	for _, id := range ids {
		missing = append(missing, Outcome{ID: id, State: "blocked", Error: "retained required reviewer is missing or changed", Report: value.Map{"complete": false}})
	}
	return missing
}

var errRetainedReviewerSelection = errors.New("retained required reviewer selection changed")

func missingReviewerError(missing []Outcome) error {
	if len(missing) != 0 {
		return errRetainedReviewerSelection
	}
	return nil
}

func (e *Engine) pinStandaloneReviewers(ctx context.Context, request Request, groups [][]config.Invocation) (bool, error) {
	scheduled, required := map[string]map[string]string{}, map[string]map[string]bool{}
	for _, phase := range []string{"start", "each_cycle", "end"} {
		owner := request.ID
		if phase != "each_cycle" {
			owner += "/" + phase
		}
		slots := collectReviewerSlots(owner, phase, request.Binding, groups)
		scheduled[phase], required[phase] = slots.ids, slots.required
	}
	missing, _, err := e.pinRequiredReviewers(ctx, request.ID, "", scheduled, required)
	return len(missing) > 0, err
}

func reviewerPhaseScope(request Request, phase string) string {
	if request.reviewerPlanOwned && !request.Invocation.Required {
		return "optional_" + phase
	}
	return phase
}

func (e *Engine) selectRetainedReviewers(ctx context.Context, request Request, phase string, groups [][]config.Invocation) (Request, [][]config.Invocation, []Outcome, error) {
	owner := request.reviewerOwner
	if owner == "" {
		owner = request.ID
	}
	slots := collectReviewerSlots(request.ID, phase, request.Binding, groups)
	scope := reviewerPhaseScope(request, phase)
	missing, blocked, err := e.pinRequiredReviewers(ctx, owner, scope,
		map[string]map[string]string{scope: slots.ids}, map[string]map[string]bool{scope: slots.required})
	if err != nil {
		return request, nil, nil, err
	}
	request, retained := retainedReviewerGroups(request, groups, slots, missing, blocked)
	return request, retained, request.unavailableReviewSlots, nil
}

// A preflight check sees the original graph identities without pinning a new
// configuration. The controller will recheck them at execution admission.
func (e *Engine) retainedReviewerDependencyGraph(request Request, groups [][]config.Invocation) (Request, [][]config.Invocation, error) {
	if e.Lifecycle == nil || hasReviewerPhase(groups, "start") || hasReviewerPhase(groups, "end") ||
		request.Inputs["task_bindings"] == nil && request.Inputs["task_dependencies"] == nil {
		return request, groups, nil
	}
	if raw, ok := value.Obj(request.Inputs["task_bindings"])[request.ID]; ok {
		binding, err := parseStageBinding(raw)
		if err != nil {
			return request, nil, err
		}
		request.Binding = binding
	}
	var missing []string
	var blocked map[string]bool
	slots := collectReviewerSlots(request.ID, "each_cycle", request.Binding, groups)
	err := e.Lifecycle.InspectPolicies(context.Background(), func(control value.Map) error {
		record, err := requiredReviewerRecord(control)
		if err != nil {
			return err
		}
		scope := request.ID + "/" + reviewerPhaseScope(request, "each_cycle")
		missing, blocked, err = reconcileReviewerSlots(record, scope, slots.ids, slots.required)
		return err
	})
	if err != nil {
		return request, nil, err
	}
	request, retained := retainedReviewerGroups(request, groups, slots, missing, blocked)
	return request, retained, nil
}

func retainedReviewerGroups(request Request, groups [][]config.Invocation, slots reviewerSlotPlan, missing []string, blocked map[string]bool) (Request, [][]config.Invocation) {
	var retained [][]config.Invocation
	request.reviewerSlots = []string{}
	index := 0
	for _, group := range groups {
		var selected []config.Invocation
		for _, call := range group {
			key := slots.keys[index]
			index++
			if !blocked[key] {
				request.reviewerSlots = append(request.reviewerSlots, slots.ids[key])
				selected = append(selected, call)
			}
		}
		if len(selected) > 0 {
			retained = append(retained, selected)
		}
	}
	request.unavailableReviewSlots = missingReviewerOutcomes(missing)
	return request, retained
}

func directReviewerSlot(owner, id string) (int, bool) {
	tail, direct := strings.CutPrefix(id, owner+"/")
	n, err := strconv.Atoi(tail)
	return n, direct && err == nil && n >= 0 && strconv.Itoa(n) == tail
}

func unavailableReviewerSlot(parent Request, id string) bool {
	if _, direct := directReviewerSlot(parent.ID, id); !direct {
		return false
	}
	for _, omitted := range parent.unavailableReviewSlots {
		if omitted.ID == id {
			return true
		}
	}
	return false
}

// An unresolved retained slot remains an unavailable dependency. Explicit
// selections can name it, and sequential reviewers still require originally
// earlier slots when they have no narrower dependency selection.
func reviewerPredecessors(parent, child Request, prior []Outcome) []Outcome {
	if len(parent.unavailableReviewSlots) == 0 {
		return prior
	}
	_, explicit := value.Obj(child.Inputs["task_dependencies"])[child.ID]
	if !explicit && !parent.sequentialReviewers {
		return prior
	}
	childIndex, _ := directReviewerSlot(parent.ID, child.ID)
	out := prior[:len(prior):len(prior)]
	for _, missing := range parent.unavailableReviewSlots {
		if index, direct := directReviewerSlot(parent.ID, missing.ID); direct && (explicit || index < childIndex) {
			out = append(out, missing)
		}
	}
	return out
}
