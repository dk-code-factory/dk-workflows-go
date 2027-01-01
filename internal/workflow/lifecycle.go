package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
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
	if original := r.originalComparisonRuntime(request); original != nil {
		return original.repositoryToolsContext(ctx, write, request, selectedOperation)
	}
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
	if write && r.Workspace != nil && request.implementation == nil {
		return nil, errors.New("managed workspace writes require the active output-effect task capability")
	}
	if write && request.Role != "implementation" {
		return nil, errors.New("source writes require the implementation role")
	}
	if write && request.implementation == nil {
		locations := r.Locations
		if locations.Home == "" && locations.Env == nil && r.Engine != nil {
			locations = r.Engine.Config.Locations
		}
		if locations.Home == "" && locations.Env == nil {
			locations = storage.Default()
		}
		request.sourceEditState, err = locations.Path("tasks")
		if err != nil {
			return nil, err
		}
	}
	if request.implementation != nil {
		request.implementation.workspace = r.Workspace
		request.implementation.reconcile = func(call context.Context) error {
			_, err := r.ReconcileExternal(call, "editing", request)
			return err
		}
		if r.PR != "" && r.Workspace != nil && request.implementation.baseline["workspace"] == nil {
			tree, treeErr := sourceEffectTree(ctx, r.Directory)
			index, indexErr := sourceIndexEvidence(ctx, r.Directory)
			if treeErr != nil || indexErr != nil {
				return nil, errors.Join(treeErr, indexErr)
			}
			if !value.Equal(tree.Resources, request.implementation.baseline["tree"]) || !value.Equal(index, request.implementation.baseline["index"]) {
				return nil, errors.New("implementation generation changed before tool delivery")
			}
			snapshot, snapshotErr := r.Workspace.Snapshot(ctx)
			if snapshotErr != nil {
				return nil, snapshotErr
			}
			request.implementation.baseline["workspace"] = snapshot
		}

		request.implementation.authority = func(ctx context.Context, action policies.Action) error {
			if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
				return err
			}
			if err := r.requireCIRound(ctx, request); err != nil {
				return err
			}
			if r.Engine != nil && r.Engine.DevelopmentGate != nil {
				if err := r.Engine.DevelopmentGate(ctx, request); err != nil {
					return err
				}
			}
			if r.Engine != nil && r.Engine.Lifecycle != nil {
				if err := r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
					if m["state"] == "canceled" {
						return errors.New("whole-workflow stop prevents source effects")
					}
					return nil
				}); err != nil {
					return err
				}
			}
			if err := r.CheckWorkspace(ctx, "editing"); err != nil {
				return err
			}
			if consumed, selected := request.Inputs["repository_setup"]; selected {
				fresh, err := r.RefreshSetupContext(ctx, request)
				if err != nil {
					return err
				}
				if !value.Equal(fresh.Inputs["repository_setup"], consumed) {
					return errors.New("consumed repository setup changed before source effect")
				}
			}
			if consumed, exists := request.Inputs["repository_decisions"]; exists {
				fresh, err := r.selectDecisionContext(ctx, request)
				if err != nil {
					return err
				}
				if !value.Equal(value.Obj(consumed)["selection_fingerprint"], value.Obj(fresh.Inputs["repository_decisions"])["selection_fingerprint"]) {
					return errors.New("consumed repository decision/knowledge changed before source effect")
				}
				if err = r.checkSourceDecisionScope(ctx, request, action, consumed); err != nil {
					return err
				}
			}
			if r.PR != "" {
				if request.lifecycle == nil {
					return errors.New("source effect requires current lifecycle preparation")
				}
				return r.CheckBoundary(ctx, "editing", *request.lifecycle, request)
			}
			return nil
		}
	}
	request = r.bindActionGate(request, ctx)
	// The source journal observes the same Runtime authority before terminal
	// accounting. Outer checks remain to detect later finite-observation races.
	pin := request.lifecycle
	request.sourceEffectObservation = func(observe context.Context) (value.Map, error) {
		workspaceErr := r.CheckWorkspace(observe, "validation")
		var permissionErr error
		if r.PR != "" {
			if pin == nil {
				permissionErr = errors.New("validation execution requires controller lifecycle preparation")
			} else {
				permissionErr = r.CheckBoundary(observe, "editing", *pin, request)
			}
		}
		integrationErr := checkIntegrationProofs(observe, request.integrationBroker, request.integrationUses)
		observation := value.Map{"workspace_current": workspaceErr == nil, "lifecycle_current": permissionErr == nil}
		if integrationErr != nil {
			observation["integration_error"] = integrationErr.Error()
		}
		if workspaceErr != nil {
			observation["workspace_error"] = workspaceErr.Error()
		}
		if permissionErr != nil {
			observation["lifecycle"] = github.LifecycleDisposition(permissionErr)
			observation["lifecycle_error"] = permissionErr.Error()
		}
		return observation, errors.Join(workspaceErr, permissionErr, integrationErr)
	}
	tools, err := ScopedRepositoryTools(r.Directory, write, request)
	if err != nil {
		return nil, err
	}
	tools = append(tools, integrationTools(request)...)
	if r.Validation != nil && !request.prDecisionReview {
		validation, effects, err := r.validationToolsForOperation(ctx, request, selectedOperation)
		if err != nil {
			return nil, err
		}
		if commitAssessmentReviewer(request) || ciRepairDiagnosis(request) {
			validation = slices.DeleteFunc(validation, func(tool agents.Tool) bool { return tool.Name != "validation_policy" })
		}
		if publishedDevelopmentReviewer(request) {
			validation = slices.DeleteFunc(validation, func(tool agents.Tool) bool {
				return tool.Name == "run_validation" || tool.Name == "refresh_validation"
			})
		}
		if developmentAlternativesReviewer(request) {
			evidenceReview := developmentComparisonPart(request) == comparisonEvidencePart
			validation = slices.DeleteFunc(validation, func(tool agents.Tool) bool {
				return tool.Name == "run_validation" || evidenceReview && (tool.Name == "refresh_validation" || tool.Name == "validation_receipt")
			})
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
				if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
					return nil, err
				}
				if writes {
					if err := r.requireCIRound(ctx, request); err != nil {
						return nil, err
					}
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
					if err := r.CheckBoundary(ctx, boundary, *request.lifecycle, request); err != nil {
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
				if writes {
					permissionErr = r.requireCIRound(ctx, request)
				}
				if r.PR != "" {
					permissionErr = errors.Join(permissionErr, r.CheckBoundary(ctx, boundary, *request.lifecycle, request))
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
		if tools[i].Name != "write_file" && tools[i].Name != "apply_file_effect" {
			continue
		}
		execute := tools[i].Execute
		tools[i].Execute = func(ctx context.Context, args json.RawMessage) (any, error) {
			if request.implementation == nil {
				if err := r.requireCIRound(ctx, request); err != nil {
					return nil, err
				}
			}
			if err := r.CheckBoundary(ctx, "editing", *request.lifecycle, request); err != nil {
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
			if request.implementation == nil {
				if err := r.requireCIRound(ctx, request); err != nil {
					return value.Map{"effect": "applied-needs-reconciliation", "receipt": result}, err
				}
			}
			if err := r.CheckBoundary(ctx, "editing", *request.lifecycle, request); err != nil {
				return value.Map{"effect": "applied-needs-reconciliation", "receipt": result, "lifecycle": github.LifecycleDisposition(err)}, err
			}
			return result, nil
		}
	}
	return tools, nil
}
