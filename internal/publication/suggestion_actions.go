package publication

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SuggestionActions serves explicit CLI and plugin requests. It does not infer
// acceptance from a bot recommendation or from a successful semantic leaf.
type SuggestionActions struct {
	Publisher SuggestionPublisher
	Journal   Journal
}

func (s SuggestionActions) Execute(ctx context.Context, action, pr string, input value.Map) (value.Map, error) {
	switch action {
	case "inspect":
		id, err := SuggestionCommentID(input["comment_id"])
		if err != nil {
			return nil, err
		}
		return s.Publisher.InspectSuggestion(ctx, pr, id)
	case "dismiss", "prepare-dismiss":
		if value.Text(input["operation"]) {
			return s.executeOperation(ctx, action, pr, input)
		}
		if input["pr"] != nil && input["pr"] != pr {
			return nil, errors.New("dismissal PR disagrees with target")
		}
		if s.Publisher.Web == nil {
			id, err := SuggestionCommentID(input["comment_id"])
			if err != nil {
				return nil, err
			}
			return s.Publisher.DismissSuggestion(ctx, pr, id, value.String(input["source_hash"]), value.String(input["reason"]))
		}
		request := value.Merge(input, value.Map{"kind": "dismiss-suggestion", "pr": pr})
		delete(request, "action")
		if request["head"] == nil {
			delete(request, "head")
		}
		if request["dismissal_reason"] == nil {
			request["dismissal_reason"] = "WONT_FIX"
		}
		// Resume the original intent before reading a now-dismissed finding. An
		// uncertain response must never turn a repeated request into a new PUT.
		operations, err := s.Journal.Operations(pr)
		if err != nil {
			return nil, err
		}
		for _, op := range operations {
			record := value.Obj(op["request"])
			approved := value.Obj(record["approved"])
			candidate := value.Clone(approved).(value.Map)
			if request["head"] == nil {
				delete(candidate, "head")
			}
			if record["kind"] == "dismiss-suggestion" && value.Equal(candidate, request) && op["status"] != "not_applied" {
				if action == "prepare-dismiss" {
					return op, nil
				}
				return s.Journal.Execute(ctx, value.String(op["operation"]), s.Publisher, false)
			}
		}
		expected, approved, err := s.Publisher.Prepare(ctx, request)
		if err != nil {
			return nil, err
		}
		op, err := s.Journal.Prepare(ctx, "dismiss-suggestion", pr, expected, approved)
		if err != nil || action == "prepare-dismiss" {
			return op, err
		}
		return s.Journal.Execute(ctx, value.String(op["operation"]), s.Publisher, false)
	case "prepare":
		if input["pr"] != nil && input["pr"] != pr {
			return nil, errors.New("suggestion request PR disagrees with target")
		}
		request := value.Merge(input, value.Map{"kind": "commit-suggestion", "pr": pr})
		delete(request, "action")
		expected, approved, err := s.Publisher.Prepare(ctx, request)
		if err != nil {
			return nil, err
		}
		return s.Journal.Prepare(ctx, "commit-suggestion", pr, expected, approved)
	case "commit", "reconcile":
		return s.executeOperation(ctx, action, pr, input)
	default:
		return nil, errors.New("suggestion action: inspect|dismiss|prepare-dismiss|prepare|commit|reconcile")
	}
}

func (s SuggestionActions) executeOperation(ctx context.Context, action, pr string, input value.Map) (value.Map, error) {
	operation := value.String(input["operation"])
	retained, err := s.Journal.Load(operation)
	if err != nil {
		return nil, err
	}
	record := value.Obj(retained["request"])
	kind := record["kind"]
	if record["target"] != pr || (kind != "commit-suggestion" && kind != "dismiss-suggestion") || (action == "commit" && kind != "commit-suggestion") || ((action == "dismiss" || action == "prepare-dismiss") && kind != "dismiss-suggestion") {
		return nil, errors.New("operation is not the requested suggestion action for this PR")
	}
	if action == "prepare-dismiss" {
		return retained, nil
	}
	return s.Journal.Execute(ctx, operation, s.Publisher, action == "reconcile")
}
