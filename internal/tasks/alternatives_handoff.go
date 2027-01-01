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
	return name == "alternatives_review_operation" || name == "alternatives_applicability" || strings.HasPrefix(name, "alternatives_governing_") || strings.HasPrefix(name, "alternatives_fix_governing_")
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
	if value.Obj(settings.Options["alternatives"])["enabled"] == false {
		if _, provided := execution["alternatives_review_operation"]; provided {
			return nil, errors.New("prior rejection requires enabled alternatives")
		}
		return paths, nil
	}
	controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
	if !ok {
		return nil, errors.New("PR task requires an alternatives controller")
	}
	var plan value.Map
	if raw, provided := execution["alternatives_review_operation"]; provided {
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
			current, e := Git(ctx, value.String(git["checkout"]), "rev-parse", "HEAD")
			if e != nil || strings.TrimSpace(string(current)) != head {
				return nil, errors.New("review checkout differs from current PR head after rejection")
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
		return value.Map{"alternatives_applicability": evidence[0]}, nil
	}
	for i, path := range evidence {
		paths[fmt.Sprintf("%s%d", prefix, i)] = path
	}
	return paths, nil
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
