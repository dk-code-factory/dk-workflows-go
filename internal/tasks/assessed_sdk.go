package tasks

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CaptureAssessedSDK uses the same identities and dependency checks as
// PrepareTasks. Only the SDK owns its completion rounds and native receipts.
func (s *Store) CaptureAssessedSDK(ctx context.Context, item value.Map) (Capture, error) {
	if taskKind(item) != "assessed-alternatives" {
		return Capture{}, errors.New("expected assessed alternatives task")
	}
	descriptor := value.Clone(item).(value.Map)
	spec, err := s.taskDefinition(ctx, descriptor, false)
	if err != nil {
		return Capture{}, err
	}
	if spec["required"] == false || len(value.Obj(spec["checklist"])) != 0 {
		return Capture{}, errors.New("SDK requires its mandatory completion contract")
	}
	delete(spec, "checklist")
	delete(spec, "required")
	spec["go_checklist"] = CompletionChecklist()
	c, err := CaptureSpec(ctx, spec)
	if err != nil {
		return Capture{}, err
	}
	c.assessed = &preparedTask{descriptor: descriptor, assignment: spec}
	return c, nil
}

func (s *Store) startAssessedSDK(ctx context.Context, c Capture, o StartOptions) (value.Map, error) {
	recoveries := value.Map{}
	if o.Recover != "" {
		recoveries[c.Key] = o.Recover
		o.Recover = ""
	}
	if !value.Equal(c.Checklist, CompletionChecklist()) || c.TaskContract != nil {
		return nil, errors.New("changed SDK completion contract")
	}
	result, err := s.startBatch(ctx, []Capture{c}, o, recoveries, map[string]preparedTask{c.Key: *c.assessed})
	if err != nil {
		return nil, err
	}
	return value.Obj(value.List(result["tasks"])[0]), nil
}
