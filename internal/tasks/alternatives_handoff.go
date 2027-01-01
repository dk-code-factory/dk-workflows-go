package tasks

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func governingOwner(item value.Map) string {
	if taskKind(item) == "completion" {
		return fixOwner
	}
	if item["skill"] == reviewerRunner && item["workflow"] != nil {
		return value.String(value.Obj(item["workflow"])["skill"])
	}
	owner := value.String(item["skill"])
	if taskKind(item) == "skill" && (owner == reviewOwner || owner == fixOwner) {
		return owner
	}
	return ""
}

func governingInput(name string) bool {
	return name == "alternatives_impact" || name == "alternatives_review_operation" || name == "alternatives_applicability" || strings.HasPrefix(name, "alternatives_governing_") || strings.HasPrefix(name, "alternatives_fix_governing_")
}

// governingPaths obtains the trusted plan independently of the worker's
// definition. The task still captures its own current Git checkout.
func (s *Store) governingPaths(ctx context.Context, item value.Map) (value.Map, error) {
	paths := value.Map{}
	owner := governingOwner(item)
	if owner == "" {
		return paths, nil
	}
	p, ok := ctx.Value(taskPolicyKey{}).(taskPolicy)
	if !ok {
		return nil, errors.New("live task policy required for PR alternatives")
	}
	options := value.Obj(item["options"])
	if workflow := value.Obj(item["workflow"]); workflow != nil {
		options = value.Obj(workflow["options"])
	}
	settings, err := p.loader.Effective(owner, value.String(s.Subject["repository"]), value.String(item["upstream"]), options)
	if err != nil {
		return nil, err
	}
	definition := value.Obj(item["definition"])
	execution := value.Obj(definition["options"])
	refs := value.Obj(execution["alternatives_evidence"])
	if _, ok := execution["alternatives_evidence"]; ok && refs == nil {
		return nil, errors.New("expected alternatives evidence object")
	}
	raw, provided := execution["alternatives_review_operation"]
	if nested, ok := refs["review_operation"]; ok {
		if provided && !value.Equal(nested, raw) {
			return nil, errors.New("conflicting review operations")
		}
		raw, provided = nested, true
	}
	_, impact := refs["impact"]
	if value.Obj(settings.Options["alternatives"])["enabled"] == false {
		if provided || impact {
			return nil, errors.New("prior rejection or impact requires enabled alternatives")
		}
		return paths, nil
	}
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return nil, errors.New("PR task requires an alternatives controller")
	}
	var plan value.Map
	if impact {
		if owner != reviewOwner || !value.Text(refs["impact"]) || provided {
			return nil, errors.New("expected incoming impact evidence without a rejection")
		}
		plan, err = controller.GoverningImpact(ctx, s, settings.Options, refs)
		if err == nil && plan["release_reviewers"] == true {
			git := value.Obj(definition["git"])
			pins := value.Obj(plan["impact_commits"])
			for _, name := range []string{"head", "base", "target"} {
				if !value.Text(pins[name]) || pins[name] != git[name] {
					return nil, fmt.Errorf("ordinary review %s differs from impact", name)
				}
			}
			if err := checkReviewCheckout(ctx, git); err != nil {
				return nil, err
			}
			if !value.Text(plan["impact_reference"]) {
				return nil, errors.New("missing impact reference")
			}
			paths["alternatives_impact"] = plan["impact_reference"]
		}
	} else if provided {
		path := value.String(raw)
		if owner != reviewOwner || !filepath.IsAbs(path) {
			return nil, errors.New("prior rejection requires incoming review and absolute operation path")
		}
		plan, err = controller.GoverningRejection(ctx, s, path)
		if err == nil && plan["release_reviewers"] == true {
			git := value.Obj(definition["git"])
			head := value.String(plan["current_head"])
			if head == "" || git["head"] != head {
				return nil, errors.New("review requires the current PR head after rejection")
			}
			if err := checkReviewCheckout(ctx, git); err != nil {
				return nil, err
			}
			paths["alternatives_review_operation"] = path
		}
	} else {
		plan, err = controller.Governing(ctx, s, owner, value.Obj(settings.Options["alternatives"]))
	}
	if err != nil {
		return nil, err
	}
	evidence := value.List(plan["governing_evidence"])
	if plan["release_reviewers"] != true || len(evidence) == 0 {
		return nil, fmt.Errorf("alternatives gate blocks %s: %s", owner, value.String(plan["outcome"]))
	}
	prefix := "alternatives_governing_"
	if owner == fixOwner {
		prefix = "alternatives_fix_governing_"
	} else if plan["outcome"] == "skipped" {
		paths["alternatives_applicability"] = evidence[0]
		return paths, nil
	}
	for i, path := range evidence {
		paths[fmt.Sprintf("%s%d", prefix, i)] = path
	}
	return paths, nil
}

func checkReviewCheckout(ctx context.Context, git value.Map) error {
	current, err := Git(ctx, value.String(git["checkout"]), "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(current)) != git["head"] {
		return errors.New("review checkout differs from current PR head")
	}
	return nil
}

func (s *Store) bindGoverning(ctx context.Context, item, definition value.Map) error {
	if governingOwner(item) == "" {
		return nil
	}
	inputs := value.Obj(definition["inputs"])
	for name := range inputs {
		if governingInput(name) {
			return errors.New("governing alternatives inputs belong to the controller")
		}
	}
	paths, err := s.governingPaths(ctx, item)
	if err != nil {
		return err
	}
	for name, path := range paths {
		inputs[name] = path
	}
	return nil
}

func (s *Store) checkGoverning(ctx context.Context, item value.Map, c Capture) error {
	if governingOwner(item) == "" {
		return nil
	}
	paths, err := s.governingPaths(ctx, item)
	if err != nil {
		return err
	}
	if paths["alternatives_review_operation"] != nil && value.Obj(c.Provenance["commits"])["head"] != value.Obj(value.Obj(item["definition"])["git"])["head"] {
		return errors.New("captured review head changed after rejection")
	}
	if paths["alternatives_impact"] != nil {
		git := value.Obj(value.Obj(item["definition"])["git"])
		for _, name := range []string{"head", "base", "target"} {
			if value.Obj(c.Provenance["commits"])[name] != git[name] {
				return errors.New("captured review revisions differ from impact")
			}
		}
	}
	actual := value.Map{}
	for name, raw := range value.Obj(c.Components["inputs"]) {
		if governingInput(name) {
			actual[name] = raw
		}
	}
	if len(actual) != len(paths) {
		return errors.New("alternatives evidence changed during task")
	}
	for name, path := range paths {
		capture, err := ResourceContext(ctx, value.String(path))
		if err != nil || !value.Equal(actual[name], capture) {
			return errors.New("alternatives evidence changed during task")
		}
	}
	return nil
}

// assessedPaths carries the same comparison into interactions, alignment
// and independent verification. Only explicit stage edges are traversed.
func (s *Store) assessedPaths(ctx context.Context, item, entries value.Map) (value.Map, error) {
	paths := value.Map{}
	add := func(name string, entry value.Map) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		record, err := s.historicalAlternative(entry)
		if err != nil {
			return err
		}
		label := "assessed_" + name
		if prior, ok := paths[label]; ok && prior != record["reference"] {
			return errors.New("conflicting assessed evidence labels")
		}
		paths[label] = record["reference"]
		return nil
	}
	for _, stage := range []string{"verification", "alignment", "interactions"} {
		if item["stage"] != stage {
			continue
		}
		deps := value.Obj(item["dependencies"])
		if stage == "interactions" {
			for name, key := range deps {
				if !strings.HasPrefix(name, "selection_") {
					continue
				}
				selection := value.Obj(entries[value.String(key)])
				comparison := value.Obj(value.Obj(selection["managed"])["dependencies"])["comparison"]
				if err := add(name+"_comparison", value.Obj(entries[value.String(comparison)])); err != nil {
					return nil, err
				}
			}
			break
		}
		next := "interactions"
		if stage == "verification" {
			next = "alignment"
		}
		parent := value.Obj(entries[value.String(deps[next])])
		for label, key := range deps {
			if err := add(label, value.Obj(entries[value.String(key)])); err != nil {
				return nil, err
			}
		}
		item = value.Obj(parent["managed"])
		if item["stage"] != next {
			return nil, errors.New("unexpected assessed prerequisite")
		}
	}
	for name, key := range value.Obj(item["dependencies"]) {
		if err := add(name, value.Obj(entries[value.String(key)])); err != nil {
			return nil, err
		}
	}
	return paths, nil
}
