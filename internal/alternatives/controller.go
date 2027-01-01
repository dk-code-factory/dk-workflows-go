package alternatives

import (
	"context"
	"errors"
	"os"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Controller is the semantic part of standalone managed PR assignments.
// Task storage owns claims, native execution proof and acceptance checklists.
type Controller struct {
	ReviewJournal func(*tasks.Store) (publication.Journal, error)
}

func (c Controller) GoverningRejection(ctx context.Context, store *tasks.Store, path string) (value.Map, error) {
	journal, err := c.reviewReader(store)
	if err != nil {
		return nil, err
	}
	history, err := store.AlternativeHistory("", reviewOwner)
	if err != nil {
		return nil, err
	}
	if value.Obj(history["route"])["kind"] == "alternatives" {
		return ReconcileRejection(ctx, store, journal, path, journal.ReviewAPI)
	}
	return ReconcileAssessedRejection(ctx, store, journal, path, journal.ReviewAPI, "")
}

func (Controller) Plan(ctx context.Context, owner string, stages value.Map) (value.Map, error) {
	return assessedPlan(ctx, owner, owner, stages)
}

func (Controller) Validate(ctx context.Context, item value.Map, c tasks.Capture, prior, report value.Map) error {
	if item["kind"] == "alternatives" || item["kind"] == "architecture" {
		return validateLegacy(ctx, item, c, prior, report)
	}
	if err := Evidence(report); err != nil {
		return err
	}
	stage := value.String(item["stage"])
	assigned := value.Obj(value.Obj(c.Components["options"])["assessed_alternatives"])
	if stage != assigned["stage"] || !value.Equal(item["decision"], assigned["decision"]) {
		return errors.New("assessed stage changed")
	}
	assessment := value.Obj(prior["assessment"])
	target := value.String(value.Obj(c.Provenance["commits"])["target"])
	switch stage {
	case "assessment":
		return Assessment(report)
	case "inventory":
		if err := Inventory(report, assessment); err != nil {
			return err
		}
		for _, raw := range value.List(report["decisions"]) {
			if _, _, err := tasks.AssessedIdentity(value.String(item["skill"]), "comparison", value.String(value.Obj(raw)["id"])); err != nil {
				return err
			}
		}
		return nil
	case "comparison":
		for _, raw := range value.List(value.Obj(prior["inventory"])["decisions"]) {
			d := value.Obj(raw)
			if d["id"] == item["decision"] && d["questionable"] == true {
				_, err := AssessedComparison(report, assessment, value.String(d["rubric"]), target, true)
				return err
			}
		}
		return errors.New("comparison requires a questionable decision")
	case "selection":
		source := value.Obj(prior["comparison"])
		compared, err := AssessedComparison(source, assessment, value.String(source["rubric"]), target, true)
		if err != nil {
			return err
		}
		policy := value.Obj(value.Obj(assigned["policy"])["selection"])
		choice, err := AssessedSelection(compared, policy, report)
		if err != nil {
			return err
		}
		if !value.Equal(choice, report["choice"]) {
			return errors.New("choice differs from computed selection")
		}
		answer := value.Obj(assigned["answer"])
		if answer != nil && (report["mode"] != "manual" || answer["choice"] != choice) {
			return errors.New("report differs from explicit user choice")
		}
		if report["mode"] == "manual" {
			if answer == nil {
				return errors.New("explicit caller selection required")
			}
			path := value.String(value.Obj(value.Obj(item["definition"])["inputs"])["user_choice"])
			if path == "" || report["user_source"] != path || !contains(value.List(report["evidence"]), path) {
				return errors.New("manual choice requires cited user input")
			}
			file, err := tasks.ResourceContext(ctx, path)
			if err != nil || file["kind"] != "file" || !value.Equal(file, value.Obj(c.Components["inputs"])["user_choice"]) {
				return errors.New("manual input changed")
			}
		}
		if choice != nil {
			return selectionReasons(report, compared, choice)
		}
		return nil
	case "interactions":
		return interactionReport(report)
	case "alignment", "verification":
		return ValidateStage(stage, report, nil, nil, false)
	}
	return errors.New("unknown assessed stage")
}

func (Controller) Governing(ctx context.Context, store *tasks.Store, consumer string, policy value.Map) (value.Map, error) {
	route, err := store.AlternativeHistory("", consumer)
	if err != nil {
		return nil, err
	}
	if value.Obj(route["route"])["kind"] == "alternatives" {
		return CheckedLegacyPlan(ctx, store, consumer, policy)
	}
	return AssessedPlan(ctx, store, consumer)
}

func (Controller) AdmitLegacy(ctx context.Context, s *tasks.Store, item value.Map, c tasks.Capture) error {
	owner := value.String(item["skill"])
	if owner == "" {
		owner = reviewOwner
	}
	stage := value.String(item["stage"])
	deps := value.Obj(item["dependencies"])
	if stage == "assessment" && len(deps) == 0 {
		return nil
	}
	snapshot, err := s.LegacyAlternativeStages(owner)
	if err != nil {
		return err
	}
	stages := value.Obj(snapshot["stages"])
	if prior := value.Obj(stages[stage]); prior != nil && prior["key"] != c.Key {
		return errors.New("conflicting initial task identity")
	}
	if stage == "alignment" || stage == "impact" {
		path := value.String(value.Obj(value.Obj(item["definition"])["inputs"])["alternatives_current_pr"])
		data, err := os.ReadFile(path)
		if err != nil || value.Hash(data) != value.Obj(value.Obj(c.Components["inputs"])["alternatives_current_pr"])["sha256"] {
			return errors.New("current PR metadata required")
		}
		metadata, err := value.Object(data)
		if _, ok := metadata["body"].(string); err != nil || !ok || metadata["headRefOid"] != value.Obj(c.Provenance["commits"])["head"] {
			return errors.New("PR metadata does not match assignment")
		}
	}
	if stage == "impact" {
		if deps["assessment"] == nil && deps["comparison"] == nil {
			return errors.New("impact requires original applicability or comparison")
		}
		for name := range deps {
			if name != "assessment" && name != "comparison" && name != "selection" {
				return errors.New("unexpected impact prerequisite")
			}
		}
		return nil
	}
	delete(stages, stage)
	var impact value.Map
	if deps["impact"] != nil {
		impact = value.Obj(stages["impact"])
		record := value.Obj(impact["record"])
		if stage != "selection" && stage != "alignment" || impact["key"] != deps["impact"] || value.Obj(record["report"])["impact"] != "nonmaterial" || !value.Equal(record["commits"], c.Provenance["commits"]) {
			return errors.New("current nonmaterial impact required")
		}
	}
	plan, err := legacyTraversal(ctx, owner, owner, stages, impact)
	if err != nil {
		return err
	}
	expected := value.Obj(value.Obj(plan["next_task"])["dependencies"])
	if stage == "selection" && impact != nil && expected != nil {
		expected["impact"] = deps["impact"]
	}
	if plan["stage"] != stage || plan["outcome"] != "review_required" || !value.Equal(deps, expected) {
		return errors.New("whole-problem assignment differs from required next stage")
	}
	return nil
}

func validateLegacy(ctx context.Context, item value.Map, c tasks.Capture, prior, report value.Map) error {
	assigned := value.Obj(value.Obj(c.Components["options"])["alternatives"])
	stage := value.String(item["stage"])
	if assigned["stage"] != stage {
		return errors.New("legacy assignment changed")
	}
	var compared value.Map
	if stage == "selection" {
		var err error
		compared, err = Comparison(value.Obj(prior["comparison"]), value.Obj(assigned["comparison_scoring"]), true)
		if err != nil {
			return err
		}
		if report["mode"] == "manual" {
			path := value.String(value.Obj(value.Obj(item["definition"])["inputs"])["user_choice"])
			if path == "" || report["user_source"] != path || !contains(value.List(report["evidence"]), path) {
				return errors.New("manual choice requires original source")
			}
			resource, err := tasks.ResourceContext(ctx, path)
			if err != nil || resource["kind"] != "file" || !value.Equal(resource, value.Obj(c.Components["inputs"])["user_choice"]) {
				return errors.New("original choice source changed")
			}
		}
	}
	return ValidateStage(stage, report, value.Obj(assigned["policy"]), compared, false)
}

// SelectionScores projects only the original, independently checked
// arithmetic for this invocation. No scores are written to the manifest.
func (Controller) SelectionScores(c tasks.Capture, prior value.Map) (value.Map, error) {
	options := value.Obj(c.Components["options"])
	source := value.Obj(prior["comparison"])
	if assigned := value.Obj(options["assessed_alternatives"]); assigned != nil {
		target := value.String(value.Obj(c.Provenance["commits"])["target"])
		compared, err := AssessedComparison(source, value.Obj(prior["assessment"]), value.String(source["rubric"]), target, true)
		if err != nil {
			return nil, err
		}
		rules := value.Obj(value.Obj(assigned["policy"])["selection"])
		return value.Map{"scores": selectionScores(compared), "weights": compared["weights"], "can_prompt": rules["mode"] != "automatic"}, nil
	}
	assigned := legacyAssignment(value.Map{"components": c.Components})
	compared, err := Comparison(source, value.Obj(assigned["comparison_scoring"]), true)
	if err != nil {
		return nil, err
	}
	return value.Map{"profile": compared["profile"], "scores": selectionScores(compared), "weights": compared["weights"]}, nil
}

func (c Controller) reviewReader(store *tasks.Store) (publication.Journal, error) {
	if c.ReviewJournal == nil {
		return publication.Journal{}, errors.New("live review journal required")
	}
	journal, err := c.ReviewJournal(store)
	if err != nil {
		return publication.Journal{}, err
	}
	if journal.ReviewAPI == nil {
		return publication.Journal{}, errors.New("live review reader required")
	}
	return journal, nil
}

func (c Controller) GoverningImpact(ctx context.Context, store *tasks.Store, options, refs value.Map) (value.Map, error) {
	journal, err := c.reviewReader(store)
	if err != nil {
		return nil, err
	}
	return IncomingGate(ctx, store, options, refs, true, journal, journal.ReviewAPI)
}
