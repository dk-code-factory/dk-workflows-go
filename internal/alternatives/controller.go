package alternatives

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Controller is the semantic part of standalone managed PR assignments.
// Task storage owns claims, native execution proof and acceptance checklists.
type Controller struct{}

func (Controller) Plan(ctx context.Context, owner string, stages value.Map) (value.Map, error) {
	return assessedPlan(ctx, owner, owner, stages)
}

func (Controller) Validate(ctx context.Context, item value.Map, c tasks.Capture, prior, report value.Map) error {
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

func (Controller) Governing(ctx context.Context, store *tasks.Store, consumer string) (value.Map, error) {
	route, err := store.AlternativeHistory("", consumer)
	if err != nil {
		return nil, err
	}
	if value.Obj(route["route"])["kind"] == "alternatives" {
		return LegacyPlan(ctx, store, consumer)
	}
	return AssessedPlan(ctx, store, consumer)
}
