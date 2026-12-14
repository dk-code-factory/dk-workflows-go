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
	case "inspect", "dismiss":
		id, err := SuggestionCommentID(input["comment_id"])
		if err != nil {
			return nil, err
		}
		if action == "inspect" {
			return s.Publisher.InspectSuggestion(ctx, pr, id)
		}
		return s.Publisher.DismissSuggestion(ctx, pr, id, value.String(input["source_hash"]), value.String(input["reason"]))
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
		operation := value.String(input["operation"])
		retained, err := s.Journal.Load(operation)
		if err != nil {
			return nil, err
		}
		record := value.Obj(retained["request"])
		if record["kind"] != "commit-suggestion" || record["target"] != pr {
			return nil, errors.New("operation is not a suggestion commit for this PR")
		}
		return s.Journal.Execute(ctx, operation, s.Publisher, action == "reconcile")
	default:
		return nil, errors.New("suggestion action: inspect|dismiss|prepare|commit|reconcile")
	}
}
