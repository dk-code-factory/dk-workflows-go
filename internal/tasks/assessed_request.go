package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const assessedRequest = "alternatives_request"

func requestArtifact(ctx context.Context, path string) (value.Map, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resource, err := ResourceContext(ctx, path)
	if err != nil || resource["kind"] != "file" {
		return nil, errors.New("direct alternatives request file required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	artifact, err := value.Object(data)
	if err != nil || resource["sha256"] != value.Hash(data) || artifact["origin"] != "user" || artifact["skill"] != "dk-workflows:dk-pr-review-alternatives" || !value.Text(artifact["source"]) || !value.Text(artifact["instruction"]) || !value.Text(artifact["id"]) {
		return nil, errors.New("expected original user instruction, source and stable ID for dk-pr-review-alternatives")
	}
	request := value.Map{"id": artifact["id"], "path": path, "resource": resource}
	if scope, ok := artifact["scope"]; ok {
		if scope != "inventory" {
			return nil, errors.New("unsupported direct alternatives scope")
		}
		request["scope"] = scope
	}
	return request, nil
}

func assessmentRequest(components value.Map) value.Map {
	return value.Obj(value.Obj(value.Obj(components["options"])["assessed_alternatives"])["request"])
}

// RequestedStages keeps the original purpose and only work already performed
// for this invocation. Prior definitions supply paths for new assignments.
func (s *Store) RequestedStages(ctx context.Context, owner, path string) (value.Map, error) {
	request, err := requestArtifact(ctx, path)
	if err != nil {
		return nil, err
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	return s.requestedStages(ctx, owner, value.Obj(m["entries"]), request)
}

func (s *Store) requestedStages(ctx context.Context, owner string, entries, request value.Map) (value.Map, error) {
	if _, _, err := AssessedIdentity(owner, "assessment", ""); err != nil {
		return nil, err
	}
	snapshot, err := s.assessedStages(owner, entries)
	if err != nil {
		return nil, err
	}
	if snapshot["owner"] != owner {
		return nil, errors.New("resume the original alternatives chain")
	}
	stages := value.Obj(snapshot["stages"])
	prior := value.Map{}
	removed := value.Map{}
	for label, raw := range stages {
		if label == "assessment" {
			continue
		}
		row := value.Obj(raw)
		entry := value.Obj(entries[value.String(row["key"])])
		components := value.Obj(row["components"])
		previous := assessmentRequest(components)
		if previous != nil {
			original, err := requestArtifact(ctx, value.String(previous["path"]))
			if err != nil || !value.Equal(original, previous) || !value.Equal(previous["resource"], value.Obj(components["inputs"])[assessedRequest]) {
				return nil, errors.New("restore original direct alternatives request")
			}
			if previous["id"] == request["id"] {
				if !value.Equal(previous, request) {
					return nil, errors.New("request ID already bound to another invocation")
				}
				continue
			}
		}
		if row["problem"] != nil {
			return nil, errors.New("recover unfinished alternatives before reassessment")
		}
		for _, rawAttempt := range value.List(entry["attempts"]) {
			attempt := value.Obj(rawAttempt)
			if attempt["capture"] == nil {
				continue
			}
			saved, err := s.captureReference(value.Obj(attempt["capture"]), value.String(attempt["fingerprint"]))
			if err != nil {
				return nil, err
			}
			if assessmentRequest(saved)["id"] == request["id"] {
				return nil, errors.New("superseded alternatives request cannot be replayed")
			}
		}
		removed[label] = row
		prior[label] = row["managed"]
		delete(stages, label)
	}
	if request["scope"] == "inventory" && stages["inventory"] != nil {
		if err := s.restoreUnchangedDecisions(entries, stages, removed); err != nil {
			return nil, err
		}
	}
	snapshot["prior"], snapshot["request"] = prior, request
	return snapshot, nil
}

// Restore a sibling only when its exact decision and execution target
// survived the inventory edit. Reopen the original result file rather than
// copying an old decision into the new manifest.
func (s *Store) restoreUnchangedDecisions(entries, stages, removed value.Map) error {
	inventory := value.Obj(stages["inventory"])
	current := value.Obj(inventory["record"])
	if current == nil {
		return nil
	}
	original := value.Obj(entries[value.String(inventory["key"])])
	for _, raw := range value.List(value.Obj(current["report"])["decisions"]) {
		decision := value.Obj(raw)
		if decision["questionable"] != true {
			continue
		}
		id := value.String(decision["id"])
		label := "comparison:" + id
		comparison := value.Obj(removed[label])
		if comparison == nil {
			continue
		}
		record := value.Obj(comparison["record"])
		if value.Obj(record["commits"])["target"] != value.Obj(current["commits"])["target"] {
			continue
		}
		inputs := value.Obj(value.Obj(comparison["components"])["inputs"])
		path, report, err := s.originalDependency(original, value.Obj(inputs["assessed_inventory"]))
		if err != nil {
			return err
		}
		for _, prior := range value.List(report["decisions"]) {
			if !value.Equal(prior, decision) {
				continue
			}
			comparison["original_inventory"] = path
			stages[label] = comparison
			selected := value.Obj(removed["selection:"+id])
			if value.Text(value.Obj(value.Obj(selected["record"])["report"])["choice"]) {
				stages["selection:"+id] = selected
			}
			break
		}
	}
	return nil
}
