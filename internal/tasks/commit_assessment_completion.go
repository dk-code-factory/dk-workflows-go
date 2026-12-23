package tasks

import (
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const FirstDraftCommitCompletionVersion = 1

// CommitAssessmentCompletion binds a journal to one accepted independent
// checklist for its original managed assessment.
type CommitAssessmentCompletion struct {
	Repository string `json:"repository"`
	Key        string `json:"key"`
	SHA256     string `json:"sha256"`
}

func (s *Store) CommitAssessmentCompletion(ctx context.Context, key, task string, native value.Map) (*CommitAssessmentCompletion, error) {
	state, _, err := s.commitAssessmentCompletion(ctx, key, task, native)
	if err != nil {
		return nil, err
	}
	return &CommitAssessmentCompletion{Repository: value.String(s.Subject["repository"]), Key: key, SHA256: value.MustDigest(state)}, nil
}

// VerifyCommitAssessmentCompletion authenticates the original capture and the
// independently accepted checklist. The original SDK output still owns the
// concerns and groups.
func VerifyCommitAssessmentCompletion(ctx context.Context, loc storage.Locations, proof CommitAssessmentCompletion, task string, native value.Map) (value.Map, error) {
	s, err := NewRepository(loc, proof.Repository, "")
	if err != nil {
		return nil, err
	}
	state, inputs, err := s.commitAssessmentCompletion(ctx, proof.Key, task, native)
	if err != nil {
		return nil, err
	}
	if proof.Repository != s.Subject["repository"] || proof.SHA256 != value.MustDigest(state) {
		return nil, errors.New("commit assessment completion reference differs from accepted evidence")
	}
	return inputs, nil
}

func (s *Store) commitAssessmentCompletion(ctx context.Context, key, task string, native value.Map) (value.Map, value.Map, error) {
	if s.Subject["subject_kind"] != "repository" || !workflowHash.MatchString(key) ||
		!structuredCommitAssessmentAssignment(task) || native["output_contract"] != StructuredCommitAssessmentVersion {
		return nil, nil, errors.New("invalid first-draft commit assessment completion identity")
	}
	manifest, err := s.Read()
	if err != nil {
		return nil, nil, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	if entry == nil || entry["claim"] != nil || entry["invalidated"] != nil || entry["checklist"] != nil {
		return nil, nil, errors.New("commit assessment completion is not current")
	}
	state, err := s.completion(entry)
	if err != nil {
		return nil, nil, err
	}
	if state["outcome"] != "complete" || len(value.List(state["checks"])) == 0 ||
		!value.Equal(state["contract"], CompletionChecklist()) {
		return nil, nil, errors.New("commit assessment has no accepted independent completion checklist")
	}
	components := value.Obj(entry["components"])
	if value.Obj(components["task"])["id"] != task || value.Obj(components["native_review"])["skill_version"] != StructuredCommitAssessmentVersion {
		return nil, nil, errors.New("commit assessment completion capture does not match its task")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := base64.StdEncoding.Strict().DecodeString(value.String(value.Obj(saved["native_execution"])["evidence"]))
	if err != nil {
		return nil, nil, err
	}
	observation, err := value.Object(encoded)
	if err != nil {
		return nil, nil, err
	}
	if saved["status"] != "complete" || !value.Equal(value.Obj(observation["invocation"])["native_result"], native) ||
		saved["original_sha256"] != native["original_sha256"] {
		return nil, nil, errors.New("commit assessment completion belongs to a different primary result")
	}
	path, err := nativeReceiptPathAt(filepath.Dir(s.Root), value.String(native["task_id"]))
	if err != nil {
		return nil, nil, err
	}
	result, err := validateNativeReceiptPath(ctx, path, task, native)
	if err != nil {
		return nil, nil, err
	}
	captured, err := s.CapturedAssignment(Capture{Key: key, Components: components})
	if err != nil {
		return nil, nil, err
	}
	execution := value.Obj(captured["execution"])
	request := value.Obj(captured["request"])
	inputs := value.Obj(request["inputs"])
	if result["provider"] != "claude" || execution["provider"] != "claude" ||
		!value.Equal(execution["first_draft_commit_completion"], FirstDraftCommitCompletionVersion) ||
		request["id"] != task || request["role"] != "reviewer" || len(value.Obj(inputs["first_draft"])) == 0 {
		return nil, nil, errors.New("commit assessment completion requires the pinned Claude first draft")
	}
	return state, inputs, nil
}
