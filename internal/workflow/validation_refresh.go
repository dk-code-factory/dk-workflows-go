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
	effects := map[string]ValidationEffect{}
	for _, op := range r.Validation.Operations {
		effects[op.ID] = op.Effect
	}
	if !r.Validation.GoTests {
		tools, err := r.Validation.Tools(ctx, request)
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
	ids := []string{}
	for id := range effects {
		ids = append(ids, id)
	}
	for _, selected := range profile.TargetedTests {
		id := GoTestOperationID(selected)
		ids = append(ids, id)
		effects[id] = ValidationTestEffect
	}
	sort.Strings(ids)
	allowedIDs := map[string]bool{}
	for _, id := range ids {
		allowedIDs[id] = true
	}
	originalCatalog := map[string]string{}
	for _, op := range r.Validation.Operations {
		originalCatalog[op.ID] = validationRecipe(op)
	}
	catalogFresh := func() error {
		current := map[string]string{}
		for _, op := range r.Validation.Operations {
			if _, exists := current[op.ID]; exists {
				return errors.New("duplicate validation catalog identity")
			}
			current[op.ID] = validationRecipe(op)
		}
		if !value.Equal(originalCatalog, current) {
			return errors.New("validation catalog changed; same-authority permission needs-refresh")
		}
		return nil
	}
	var mu sync.Mutex
	var run *agents.Tool
	diagnostic := ""
	rebuild := func(ctx context.Context) error {
		run = nil
		if err := catalogFresh(); err != nil {
			diagnostic = err.Error()
			return err
		}
		b, err := r.validationBrokerContext(ctx, request)
		if err != nil {
			diagnostic = err.Error()
			return err
		}
		tools, err := b.Tools(ctx, request)
		if err != nil {
			diagnostic = err.Error()
			return err
		}
		for i := range tools {
			if tools[i].Name == "run_validation" {
				selected := tools[i]
				run = &selected
			}
		}
		diagnostic = ""
		if run == nil {
			diagnostic = "no accepted targeted test operation"
		}
		return nil
	}
	// Failure here withholds only validation execution, never existing source
	// access. The explicit refresh below can re-admit repaired evidence.
	_ = rebuild(ctx)
	emptySchema := map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
	status := func() value.Map {
		return value.Map{"profile": profile, "operations": ids, "available": run != nil, "validation_unavailable": diagnostic, "implementation": "local", "repair": "local", "targeted_test": "local", "broad_validation": profile.BroadLocation}
	}
	tools := []agents.Tool{{Name: "validation_policy", Description: "Read the retained validation policy and actionable availability diagnostics. Source repair remains independently authorized.", InputSchema: emptySchema, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return status(), ctx.Err()
	}}, {Name: "refresh_validation", Description: "Rebuild validation evidence after authorized source repair for the same accepted tests, profile and source scope. No request, permission or budget changes.", InputSchema: emptySchema, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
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
		tools = append(tools, agents.Tool{Name: "run_validation", Description: "Run exactly one accepted controller-registered operation against its currently admitted evidence; refresh explicitly after repair.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "enum": ids}}, "required": []string{"operation"}, "additionalProperties": false}, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			args, err := value.Object(raw)
			if err != nil || len(args) != 1 || !allowedIDs[value.String(args["operation"])] {
				return nil, errors.New("only an originally accepted validation operation may run")
			}
			mu.Lock()
			defer mu.Unlock()
			if err := catalogFresh(); err != nil {
				return nil, err
			}
			if run == nil {
				return nil, errors.New("validation unavailable: " + diagnostic + "; repair source then refresh_validation")
			}
			return run.Execute(ctx, raw)
		}})
	}
	return tools, effects, nil
}
