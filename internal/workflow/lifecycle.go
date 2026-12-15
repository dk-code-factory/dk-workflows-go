package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// RepositoryTools is the context-free compatibility entry. Production callers
// use RepositoryToolsContext so cancellation also stops initial admission.
// Both attach lifecycle checks to local writes and preserve effect receipts.
func (r *Runtime) RepositoryTools(write bool, request Request) ([]agents.Tool, error) {
	return r.RepositoryToolsContext(context.Background(), write, request)
}

// RepositoryToolsContext carries workflow cancellation through initial native
// metadata admission for SDK delivery. Deterministic controllers share the
// private implementation with their already selected validation operation.
func (r *Runtime) RepositoryToolsContext(ctx context.Context, write bool, request Request) ([]agents.Tool, error) {
	return r.repositoryToolsContext(ctx, write, request, "")
}

// A deterministic validation controller prepares only its already selected ID;
// SDK delivery uses the complete original catalog through RepositoryToolsContext.
func (r *Runtime) repositoryToolsContext(ctx context.Context, write bool, request Request, selectedOperation string) ([]agents.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var err error
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		return nil, err
	}
	var freezeErr error
	request.DecisionPolicies, freezeErr = policies.Freeze(request.DecisionPolicies)
	if freezeErr != nil {
		return nil, freezeErr
	}
	if write && r.Workspace != nil {
		return nil, errors.New("managed workspace writes require the output-effect controller")
	}
	tools, err := ScopedRepositoryTools(r.Directory, write, request)
	if err != nil {
		return nil, err
	}
	if request.DecisionPolicies != nil || request.development != nil {
		for i := range tools {
			if tools[i].Name != "write_file" {
				continue
			}
			execute := tools[i].Execute
			tools[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
				var input struct {
					Path string `json:"path"`
				}
				if err := json.Unmarshal(args, &input); err != nil {
					return nil, err
				}
				selection, err := tasks.SelectSourcePaths(ctx, r.Directory, []string{input.Path})
				if err != nil {
					return nil, err
				}
				paths := append(append([]string{}, selection.Files...), selection.Missing...)
				for _, route := range selection.Routes {
					paths = append(paths, value.String(route))
				}
				if err := policies.CheckWriteSources(request.DecisionPolicies, r.policyResolver(), policyWriteContext(request, paths)); err != nil {
					return nil, err
				}
				if err := checkDevelopmentWrite(ctx, request, paths, true); err != nil {
					return nil, err
				}
				return execute(ctx, args)
			}
		}
	}
	if r.Validation != nil {
		validation, effects, err := r.validationToolsForOperation(ctx, request, selectedOperation)
		if err != nil {
			return nil, err
		}
		for i := range validation {
			if validation[i].Name != "run_validation" && validation[i].Name != "refresh_validation" {
				continue
			}
			execute := validation[i].Execute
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
				// A nil interface is a broker rejection before callback entry.
				// Callback nil maps are boxed as non-nil interfaces by the broker.
				if executeErr != nil && result == nil {
					return nil, executeErr
				}
				if receipt, ok := result.(value.Map); ok && receipt == nil {
					result = nil
				}

				workspaceErr := r.CheckWorkspace(ctx, "validation")
				var permissionErr error
				if r.PR != "" {
					permissionErr = r.CheckBoundary(ctx, boundary, *request.lifecycle)
				}
				if workspaceErr != nil || permissionErr != nil || (writes && executeErr != nil) {
					disposition := "validation-needs-reconciliation"
					if writes {
						disposition = "applied-needs-reconciliation"
						if executeErr != nil {
							disposition = "uncertain-needs-reconciliation"
						}
					}
					reconciliation := value.Map{"effect": disposition, "effect_uncertain": writes && executeErr != nil}
					if result != nil {
						reconciliation["receipt"] = result
					}
					if permissionErr != nil {
						reconciliation["lifecycle"] = github.LifecycleDisposition(permissionErr)
					}
					return reconciliation, errors.Join(executeErr, workspaceErr, permissionErr)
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
			if request.development != nil {
				if err := request.development.Current(ctx); err != nil {
					return value.Map{"effect": "applied-needs-reconciliation", "receipt": result}, err
				}
			}
			if err := r.CheckBoundary(ctx, "editing", *request.lifecycle); err != nil {
				return value.Map{"effect": "applied-needs-reconciliation", "receipt": result, "lifecycle": github.LifecycleDisposition(err)}, err
			}
			return result, nil
		}
	}
	return tools, nil
}
