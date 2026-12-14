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
		broker, err := r.validationBroker(request)
		if err != nil {
			return nil, err
		}
		validation, err := broker.Tools(context.Background(), request)
		if err != nil {
			return nil, err
		}
		for i := range validation {
			if validation[i].Name != "run_validation" {
				continue
			}
			execute := validation[i].Execute
			effects := map[string]ValidationEffect{}
			for _, op := range broker.Operations {
				effects[op.ID] = op.Effect
			}
			validation[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
				decoded, err := value.Object(args)
				if err != nil {
					return nil, err
				}
				writes := effects[value.String(decoded["operation"])] == ValidationSourceWrite
				if writes && (!write || request.Role != "implementation") {
					return nil, errors.New("validation source writes require explicit write authorization and implementation role")
				}
				if writes && r.Workspace != nil {
					return nil, errors.New("managed validation writes require an output-effect controller")
				}
				if err := r.CheckWorkspace(ctx, "validation"); err != nil {
					return nil, err
				}
				boundary := "ci"
				if writes {
					boundary = "editing"
				}
				if r.PR != "" {
					if request.lifecycle == nil {
						return nil, errors.New("validation execution requires controller lifecycle preparation")
					}
					if err := r.CheckBoundary(ctx, boundary, *request.lifecycle); err != nil {
						return nil, err
					}
				}
				result, executeErr := execute(ctx, args)
				if executeErr != nil && result == nil {
					return nil, executeErr
				}
				if workspaceErr := r.CheckWorkspace(ctx, "validation"); workspaceErr != nil {
					return value.Map{"effect": "validation-needs-reconciliation", "receipt": result}, errors.Join(executeErr, workspaceErr)
				}
				if writes && r.PR != "" {
					if postErr := r.CheckBoundary(ctx, "editing", *request.lifecycle); postErr != nil {
						return value.Map{"effect": "applied-needs-reconciliation", "receipt": result, "lifecycle": github.LifecycleDisposition(postErr)}, errors.Join(executeErr, postErr)
					}
				}
				return result, executeErr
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
