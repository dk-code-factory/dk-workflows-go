package alternatives

import (
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Record is a validated original result supplied by the host's task store.
// Handle is the native invocation identity, never a model-declared identity.
type Record struct {
	Report value.Map
	Handle string
}
type Gate struct {
	Policy     value.Map
	Target     string
	HasPR, Fix bool
	Records    map[string]Record
	// UserChoices contains only explicit caller inputs, not model-generated text.
	UserChoices       map[string]value.Map
	selectionPolicies map[string]value.Map
}
type Step struct {
	Outcome          string `json:"outcome"`
	Stage            string `json:"stage,omitempty"`
	Decision         string `json:"decision,omitempty"`
	ReleaseReviewers bool   `json:"release_reviewers"`
	RequiredChanges  string `json:"required_changes,omitempty"`
}

func (g Gate) report(key string) (value.Map, bool, error) {
	r, exists := g.Records[key]
	if !exists {
		return nil, false, nil
	}
	if r.Report["complete"] != true {
		return nil, false, errors.New("retained alternatives stage is incomplete: " + key)
	}
	if !text(r.Handle) {
		return nil, false, errors.New("alternatives stage requires original native receipt: " + key)
	}
	if err := Evidence(r.Report); err != nil {
		return nil, false, err
	}
	return r.Report, true, nil
}

// Next is a deterministic gate: it requests one missing semantic responsibility
// or returns a settled disposition. No model controls traversal or release.
func (g Gate) Next() (Step, error) {
	return g.next(g.report)
}

func (g *Gate) next(report func(string) (value.Map, bool, error)) (Step, error) {
	missing := func(stage, decision string) Step {
		return Step{Outcome: "review_required", Stage: stage, Decision: decision}
	}
	assessment, found, err := report("assessment")
	if err != nil {
		return Step{}, err
	}
	if !found {
		return missing("assessment", ""), nil
	}
	if err = Assessment(assessment); err != nil {
		return Step{}, err
	}
	inventory, found, err := report("inventory")
	if err != nil {
		return Step{}, err
	}
	if !found {
		return missing("inventory", ""), nil
	}
	if err = Inventory(inventory, assessment); err != nil {
		return Step{}, err
	}
	for _, raw := range value.List(inventory["decisions"]) {
		d := value.Obj(raw)
		if d["questionable"] != true {
			continue
		}
		id := value.String(d["id"])
		comparison, found, err := report("comparison:" + id)
		if err != nil {
			return Step{}, err
		}
		if !found {
			return missing("comparison", id), nil
		}
		compared, err := AssessedComparison(comparison, assessment, value.String(d["rubric"]), g.Target, g.HasPR)
		if err != nil {
			return Step{}, err
		}
		selected, found, err := report("selection:" + id)
		if err != nil {
			return Step{}, err
		}
		if !found {
			return missing("selection", id), nil
		}
		selectionPolicy := value.Obj(g.Policy["selection"])
		if pinned, ok := g.selectionPolicies[id]; ok {
			selectionPolicy = pinned
		}
		mode := value.String(selectionPolicy["mode"])
		if selected["choice"] != nil && (mode == "automatic" || mode == "manual" || mode == "semi-manual") {
			// Selection mode controls new choices. Settled original choices
			// retain both forms; score, feasibility and caller-source checks
			// still apply to the retained report.
			selectionPolicy = value.Merge(selectionPolicy, value.Map{"mode": "semi-manual"})
		}
		choice, err := AssessedSelection(compared, selectionPolicy, selected)
		if err != nil {
			return Step{}, err
		}
		if !value.Equal(choice, selected["choice"]) {
			return Step{}, errors.New("selection disagrees with deterministic score and feasibility rules")
		}
		if selected["mode"] == "manual" {
			user := g.UserChoices[id]
			if user == nil || user["choice"] != choice || user["user_source"] != selected["user_source"] || !contains(value.List(selected["evidence"]), user["user_source"]) {
				return Step{}, errors.New("manual selection requires its original explicit caller source")
			}
		}
		if choice == nil {
			return Step{Outcome: "choice_pending", Stage: "selection", Decision: id}, nil
		}
		if err := selectionReasons(selected, compared, choice); err != nil {
			return Step{}, err
		}
	}
	interactions, found, err := report("interactions")
	if err != nil {
		return Step{}, err
	}
	if !found {
		return missing("interactions", ""), nil
	}
	if err := interactionReport(interactions); err != nil {
		return Step{}, err
	}
	compatible := value.Bool(interactions["compatible"])
	if !compatible {
		return Step{Outcome: "interactions_blocked"}, nil
	}
	alignment, found, err := report("alignment")
	if err != nil {
		return Step{}, err
	}
	if !found {
		return missing("alignment", ""), nil
	}
	if err = ValidateStage("alignment", alignment, nil, nil, false); err != nil {
		return Step{}, err
	}
	switch alignment["alignment"] {
	case "aligned":
		return Step{Outcome: "planned", ReleaseReviewers: true}, nil
	case "uncertain":
		return Step{Outcome: "alignment_blocked"}, nil
	case "mismatch":
		if g.Fix {
			return Step{Outcome: "planned", ReleaseReviewers: true, RequiredChanges: value.String(alignment["required_changes"])}, nil
		}
		verification, found, err := report("verification")
		if err != nil {
			return Step{}, err
		}
		if !found {
			return missing("verification", ""), nil
		}
		if g.Records["verification"].Handle == g.Records["alignment"].Handle {
			return Step{}, errors.New("design mismatch requires independent native verification")
		}
		if err = ValidateStage("verification", verification, nil, nil, false); err != nil {
			return Step{}, err
		}
		if verification["disposition"] == "confirmed" {
			return Step{Outcome: "mismatch_verified", RequiredChanges: value.String(verification["required_changes"])}, nil
		}
		return Step{Outcome: "alignment_blocked"}, nil
	}
	return Step{}, fmt.Errorf("unsupported alignment: %v", alignment["alignment"])
}
func contains(items []any, wanted any) bool {
	for _, item := range items {
		if value.Equal(item, wanted) {
			return true
		}
	}
	return false
}

func selectionReasons(selected, compared value.Map, choice any) error {
	reasons := value.Obj(selected["rejection_reasons"])
	if !text(selected["reason"]) || len(reasons) != len(value.List(compared["solutions"]))-1 {
		return errors.New("settled choice requires reason and all rejection rationales")
	}
	for _, raw := range value.List(compared["solutions"]) {
		s := value.Obj(raw)
		if s["id"] != choice && !text(reasons[value.String(s["id"])]) {
			return errors.New("missing rejected alternative rationale")
		}
	}
	return nil
}
func interactionReport(interactions value.Map) error {
	compatible, ok := interactions["compatible"].(bool)
	if !ok || !text(interactions["reason"]) || !compatible && !text(interactions["required_changes"]) {
		return errors.New("interactions require compatible boolean and supported resolution")
	}

	return nil
}
