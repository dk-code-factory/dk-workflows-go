package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Repair/source tools are independent of unavailable validation evidence. This
// session can refresh only the same accepted authority, selectors and source
// scope. It does not modify the request, native claims, retries or task budgets.
func (r *Runtime) validationTools(ctx context.Context, request Request) ([]agents.Tool, map[string]ValidationEffect, error) {
	return r.validationToolsForOperation(ctx, request, "")
}

func (r *Runtime) validationToolsForOperation(ctx context.Context, request Request, selectedOperation string) ([]agents.Tool, map[string]ValidationEffect, error) {
	effects := map[string]ValidationEffect{}
	for _, op := range r.Validation.Operations {
		effects[op.ID] = op.Effect
	}
	if !r.Validation.GoTests {
		b := *r.Validation
		b.PR = r.PR
		if selectedOperation != "" {
			b.Operations = nil
			for _, op := range r.Validation.Operations {
				if op.ID == selectedOperation {
					b.Operations = append(b.Operations, op)
				}
			}
		}
		tools, err := b.Tools(ctx, request)
		return tools, effects, err
	}
	profile, err := config.DecodeValidationProfile(value.Clone(request.ValidationProfile))
	if err != nil {
		return nil, nil, err
	}
	request.ValidationProfile = profile
	if request.Validation != nil {
		request.Validation, err = config.DecodeValidation(value.Clone(request.Validation))
		if err != nil {
			return nil, nil, err
		}
	}
	if request.Binding != nil {
		binding := *request.Binding
		if binding.Paths != nil {
			paths := append([]string{}, (*binding.Paths)...)
			binding.Paths = &paths
		}
		if binding.Inputs != nil {
			inputs := append([]string{}, (*binding.Inputs)...)
			binding.Inputs = &inputs
		}
		request.Binding = &binding
	}
	if request.sourceFiles != nil {
		files := map[string]bool{}
		for name, allowed := range request.sourceFiles {
			files[name] = allowed
		}
		request.sourceFiles = files
	}

	original := map[string]ValidationOperation{}
	projects := map[string]bool{}
	counts := map[string]int{}
	for _, op := range r.Validation.Operations {
		op.Changes = append(op.Changes[:0:0], op.Changes...)
		op.Paths = append([]string{}, op.Paths...)
		op.Tests = append([]SelectedTest(nil), op.Tests...)
		original[op.ID] = op
		counts[op.ID]++
	}
	projectIDs, projectErr := projectRecipeIDs(ctx, r.Directory)
	if projectErr != nil {
		return nil, nil, projectErr
	}
	for _, id := range projectIDs {
		projects[id] = true
		counts[id]++
		effects[id] = ValidationReadOnly
		if kind, _ := projectOperationKind(id); kind == TargetedTest {
			effects[id] = ValidationTestEffect
		}
	}
	native := map[string]config.GoTestSelection{}
	for _, test := range profile.TargetedTests {
		id := GoTestOperationID(test)
		native[id] = test
		counts[id]++
		effects[id] = ValidationTestEffect
	}
	ids := []string{}
	for id := range counts {
		if selectedOperation != "" && id != selectedOperation {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	// Only the selected original custom recipe can revoke its authority.
	// New, removed or malformed unrelated catalog rows cannot expand or block it.
	recipeFresh := func(id string) error {
		if counts[id] != 1 {
			return errors.New("duplicate original validation operation identity")
		}
		if projects[id] {
			return nil
		}
		found := 0
		for _, op := range r.Validation.Operations {
			if op.ID != id {
				continue
			}
			found++
			if _, isNative := native[id]; isNative || validationRecipe(op) != validationRecipe(original[id]) || op.Execute == nil {
				return errors.New("selected validation recipe changed; permission needs-refresh")
			}
		}
		if _, isNative := native[id]; !isNative && found != 1 {
			return errors.New("selected validation recipe removed or duplicated; permission needs-refresh")
		}
		return nil
	}
	var mu sync.Mutex
	runs := map[string]agents.Tool{}
	diagnostics := map[string]string{}
	var projectBatch map[string]ValidationOperation
	var projectBatchErr error
	rebuildOne := func(ctx context.Context, id string, shared *config.SetupInventory) error {
		delete(runs, id)
		if err := recipeFresh(id); err != nil {
			return err
		}
		b := *r.Validation
		b.PR = r.PR
		b.Operations = nil
		if projects[id] {
			kind, _ := projectOperationKind(id)
			if err := admitValidation(profile, kind); err != nil {
				return err
			}
			if projectBatchErr != nil {
				return projectBatchErr
			}
			op, exists := projectBatch[id]
			if !exists {
				return errors.New("original project adapter unavailable")
			}
			b.Operations = []ValidationOperation{op}
		} else if test, ok := native[id]; ok {
			ops, err := goTestOperations(ctx, r.Directory, []config.GoTestSelection{test})
			if err != nil {
				return err
			}
			b.Operations = ops
		} else {
			b.Operations = []ValidationOperation{original[id]}
		}
		tools, err := b.toolsWithSetup(ctx, request, shared)
		if err != nil {
			return err
		}
		for _, tool := range tools {
			if tool.Name == "run_validation" {
				runs[id] = tool
				return nil
			}
		}
		return errors.New("accepted validation operation unavailable")
	}
	rebuild := func(ctx context.Context) error {
		unavailable := func(err error) error {
			clear(runs)
			for _, id := range ids {
				diagnostics[id] = err.Error()
			}
			return err
		}
		var failures []error
		projectBatch, projectBatchErr = map[string]ValidationOperation{}, nil
		selectedProjects := []string{}
		for _, id := range projectIDs {
			if selectedOperation != "" && id != selectedOperation {
				continue
			}
			kind, _ := projectOperationKind(id)
			if admitValidation(profile, kind) == nil {
				selectedProjects = append(selectedProjects, id)
			}
		}
		if len(selectedProjects) > 0 {
			var catalog []ValidationOperation
			catalog, projectBatchErr = projectOperations(ctx, r.Directory, r.Validation.Config.Locations, selectedProjects...)
			for _, op := range catalog {
				projectBatch[op.ID] = op
			}
		}
		var shared *config.SetupInventory
		if len(ids) > 0 && r.Validation.Directory != "" {
			inventory, err := r.Validation.setupInventory(ctx, request)
			if err != nil {
				return unavailable(err)
			}
			shared = &inventory
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return unavailable(err)
			}
			err := rebuildOne(ctx, id, shared)
			if ctx.Err() != nil {
				return unavailable(ctx.Err())
			}
			if err != nil {
				diagnostics[id] = err.Error()
				failures = append(failures, err)
			} else {
				delete(diagnostics, id)
			}
		}
		if len(runs) == 0 {
			return errors.Join(failures...)
		}
		return nil
	}
	if err := rebuild(ctx); err != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	emptySchema := map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
	status := func() value.Map {
		available := make([]string, 0, len(runs))
		for id := range runs {
			available = append(available, id)
		}
		sort.Strings(available)
		result := validationPolicyStatus(ctx, request, ids, true)
		result["available"] = len(runs) > 0
		result["available_operations"] = available
		result["validation_unavailable"] = value.Clone(diagnostics)
		return result
	}
	tools := []agents.Tool{{Name: "validation_policy", Description: "Read retained validation policy, routing and per-operation availability diagnostics.", InputSchema: emptySchema, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return status(), ctx.Err()
	}}, {Name: "refresh_validation", Description: "Rebuild evidence independently for the same accepted operations, profile and source scope after repair. No request, permission or budget changes.", InputSchema: emptySchema, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
		args, err := value.Object(raw)
		if err != nil || len(args) != 0 {
			return nil, errors.New("validation refresh accepts only an empty object")
		}
		mu.Lock()
		defer mu.Unlock()
		err = rebuild(ctx)
		return status(), err
	}}}
	if len(ids) > 0 {
		tools = append(tools, agents.Tool{Name: "validation_receipt", Description: "Inspect the latest historical execution receipt or uncertain intent for an originally registered operation. Reconcile already written terminal evidence without executing anything.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "enum": ids}}, "required": []string{"operation"}, "additionalProperties": false}, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			args, err := value.Object(raw)
			id := value.String(args["operation"])
			if err != nil || len(args) != 1 || counts[id] == 0 {
				return nil, errors.New("receipt inspection requires one originally registered operation")
			}
			b := *r.Validation
			b.PR = r.PR
			store, err := b.executionStore()
			if err != nil {
				return nil, err
			}
			return store.ProjectExecutionStatus(ctx, request.ID, id)
		}})
		tools = append(tools, agents.Tool{Name: "run_validation", Description: "Run one originally accepted controller operation against its currently admitted evidence; refresh after repair.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "enum": ids}}, "required": []string{"operation"}, "additionalProperties": false}, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			args, err := value.Object(raw)
			id := value.String(args["operation"])
			if err != nil || len(args) != 1 || counts[id] == 0 {
				return nil, errors.New("only an originally accepted validation operation may run")
			}
			mu.Lock()
			defer mu.Unlock()
			if err := recipeFresh(id); err != nil {
				return nil, err
			}
			run, ok := runs[id]
			if !ok {
				return nil, errors.New("validation unavailable: " + diagnostics[id] + "; repair source then refresh_validation")
			}
			return run.Execute(ctx, raw)
		}})
	}
	return tools, effects, nil
}
