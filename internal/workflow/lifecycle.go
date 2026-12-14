package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// RepositoryTools attaches controller-owned lifecycle checks to each local
// write. Managed editing still requires its separate output-effect controller.
// A post-write race preserves the edit and returns its receipt for recovery.
func (r *Runtime) RepositoryTools(write bool, request Request) ([]agents.Tool, error) {
	if write && r.Workspace != nil {
		return nil, errors.New("managed workspace writes require the output-effect controller")
	}
	tools, err := ScopedRepositoryTools(r.Directory, write, request)
	if err != nil || !write || r.PR == "" {
		return tools, err
	}
	if request.lifecycle == nil {
		return nil, errors.New("PR writes require controller lifecycle preparation")
	}
	for i := range tools {
		if tools[i].Name != "write_file" {
			continue
		}
		execute := tools[i].Execute
		tools[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
			if err := r.CheckBoundary(ctx, "editing", *request.lifecycle); err != nil {
				return nil, err
			}
			result, err := execute(ctx, args)
			if err != nil {
				return result, err
			}
			if err := r.CheckBoundary(ctx, "editing", *request.lifecycle); err != nil {
				return value.Map{"effect": "applied-needs-reconciliation", "receipt": result, "lifecycle": github.LifecycleDisposition(err)}, err
			}
			return result, nil
		}
	}
	return tools, nil
}
