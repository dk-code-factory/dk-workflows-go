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
	if err != nil {
		return nil, err
	}
	if r.Validation != nil {
		validation, err := r.Validation.Tools(context.Background(), request)
		if err != nil {
			return nil, err
		}
		for i := range validation {
			if validation[i].Name != "run_validation" {
				continue
			}
			execute := validation[i].Execute
			validation[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
				if r.Workspace != nil {
					decoded, err := value.Object(args)
					if err != nil {
						return nil, err
					}
					for _, op := range r.Validation.Operations {
						if op.ID == value.String(decoded["operation"]) && op.Kind == BroadFormatter {
							return nil, errors.New("managed formatters require an output-effect controller")
						}
					}
				}
				if err := r.CheckWorkspace(ctx, "validation"); err != nil {
					return nil, err
				}
				if r.PR != "" {
					if request.lifecycle == nil {
						return nil, errors.New("validation execution requires controller lifecycle preparation")
					}
					if err := r.CheckBoundary(ctx, "ci", *request.lifecycle); err != nil {
						return nil, err
					}
				}
				return execute(ctx, args)
			}
		}
		tools = append(tools, validation...)
	}
	if !write || r.PR == "" {
		return tools, nil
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
