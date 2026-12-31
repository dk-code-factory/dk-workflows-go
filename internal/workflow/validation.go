package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type ValidationKind string

const (
	TargetedTest   ValidationKind = "targeted_test"
	BroadBuild     ValidationKind = "broad_build"
	BroadSuite     ValidationKind = "broad_suite"
	BroadFormatter ValidationKind = "broad_formatter"
	BroadLinter    ValidationKind = "broad_linter"
)

// SelectedTest is controller evidence, never model-supplied command metadata.
// Compilation is part of this test operation, not a separately relabeled build.
type SelectedTest struct {
	Path string
	Name string
}

// ValidationOperation is a trusted Go recipe. The model can select its ID but
// cannot supply a command, classification, source scope, or execution callback.
type ValidationEffect string

const (
	ValidationReadOnly    ValidationEffect = "read_only"
	ValidationSourceWrite ValidationEffect = "source_write"
	ValidationTestEffect  ValidationEffect = "selected_test"
)

type ValidationOperation struct {
	Changes     []policies.Change // trusted exact source-effect plan; nil keeps unknown effects restrictive
	ID          string
	Revision    string // controller-owned version of the callback and all its external inputs
	Kind        ValidationKind
	Effect      ValidationEffect
	Tests       []SelectedTest
	Paths       []string
	Execute     func(context.Context) (value.Map, error)
	goEvidence  *goTestEvidence // private compiler inputs; never repository tool scope
	command     *projectCommand // closed production adapter; no worker-supplied executable/argv
	environment []string
	tool        value.Map
	project     bool
}

type ValidationBroker struct {
	Config                          config.Loader
	Repository, Upstream, Directory string
	Operations                      []ValidationOperation
	GoTests                         bool
	ReuseContract                   string // immutable caller assertion covering uncaptured execution inputs
	PR                              string
}

// ValidationRoute keeps implementation and repair local. A CI profile sends
// broad validation to CI, without implying that the CI round scheduler exists.
func ValidationRoute(profile *config.ValidationProfile, phase string) (string, error) {
	if err := profile.Validate(); err != nil {
		return "", err
	}
	switch phase {
	case "implementation", "repair", "targeted_test":
		return "local", nil
	case "broad_validation":
		return profile.BroadLocation, nil
	default:
		return "", errors.New("unsupported validation phase")
	}
}

func admitValidation(profile *config.ValidationProfile, kind ValidationKind) error {
	if err := profile.Validate(); err != nil {
		return err
	}
	switch kind {
	case TargetedTest:
		return nil
	case BroadBuild, BroadSuite, BroadFormatter, BroadLinter:
		if profile.BroadLocation != "local" {
			return errors.New("CI validation profile prohibits broad local validation")
		}
		for _, c := range profile.Constraints {
			if c.Kind == "no_local_broad" {
				return fmt.Errorf("sourced validation constraint prohibits broad local validation: %s", c.Source)
			}
		}
		return nil
	default:
		return errors.New("unsupported validation operation")
	}
}

func validationRecipe(op ValidationOperation) string {
	recipe := value.Map{"id": op.ID, "revision": op.Revision, "kind": op.Kind, "tests": op.Tests, "paths": op.Paths, "effect": op.Effect}
	if op.Changes != nil {
		recipe["changes"] = op.Changes
	}
	if op.command != nil {
		name, args, _ := op.command.arguments()
		recipe["command"] = value.Map{"executable": name, "arguments": args, "tool": op.tool, "environment": value.MustDigest(op.environment)}
	}
	return value.MustDigest(recipe)
}

var testIdentity = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/-]*$`)

func validateOperation(op ValidationOperation, request Request) error {
	if !testIdentity.MatchString(op.ID) || !testIdentity.MatchString(op.Revision) || op.Execute == nil || len(op.Paths) == 0 {
		return errors.New("validation recipe requires identity, executor and scoped evidence")
	}
	if op.Effect != ValidationReadOnly && op.Effect != ValidationSourceWrite && op.Effect != ValidationTestEffect {
		return errors.New("validation recipe requires an explicit supported effect declaration")
	}
	if op.Effect == ValidationTestEffect && op.Kind != TargetedTest {
		return errors.New("selected-test effects cannot authorize broad validation")
	}
	raw := make([]any, len(op.Paths))
	for i, p := range op.Paths {
		raw[i] = p
	}
	if _, err := parseStageBinding(value.Map{"paths": raw}); err != nil {
		return err
	}
	for _, p := range op.Paths {
		if !sourceSelected(p, sourcePaths(request)) {
			return errors.New("validation recipe is outside assigned source scope")
		}
		if request.sourceFiles != nil && !request.sourceFiles[p] {
			return errors.New("validation evidence is outside captured tool allowlist")
		}
	}
	switch op.Kind {
	case TargetedTest:
		if len(op.Tests) == 0 {
			return errors.New("targeted validation requires selected-test evidence")
		}
		seen := map[string]bool{}
		for _, test := range op.Tests {
			key := test.Path + "/" + test.Name
			if !testIdentity.MatchString(test.Name) || seen[key] {
				return errors.New("selected test must have an exact, distinct identity")
			}
			seen[key] = true
			found := false
			for _, p := range op.Paths {
				found = found || test.Path == p
			}
			if !found {
				return errors.New("selected test is missing its source evidence")
			}
		}
	case BroadBuild, BroadSuite, BroadFormatter, BroadLinter:
		if len(op.Tests) != 0 {
			return errors.New("broad recipes cannot claim selected-test evidence")
		}
	default:
		return errors.New("unsupported validation recipe kind")
	}
	return nil
}

func (b *ValidationBroker) checkProfile(request Request, broad bool) error {
	if request.development != nil {
		if err := request.development.checkValidation(broad); err != nil {
			return err
		}
	}
	p := request.ValidationProfile
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Repository != b.Repository || p.Upstream != b.Upstream {
		return errors.New("validation policy context changed")
	}
	// Always reject malformed policy. Targeted access does not depend on the
	// broad location, so a valid broad-only change cannot revoke its permission.
	if !broad {
		current, err := b.Config.Validation(b.Repository, b.Upstream, request.Validation)
		if err != nil {
			return err
		}
		if !value.Equal(current.TargetedTests, p.TargetedTests) || current.TestProvenance != p.TestProvenance {
			return errors.New("selected test policy changed; execution permission needs-refresh")
		}
		return nil
	}
	return b.Config.CheckValidation(p, request.Validation)
}

// The original development request can restrict the PR's local validation route.
func validationPolicyStatus(ctx context.Context, request Request, ids []string, project bool) value.Map {
	route := request.ValidationProfile.BroadLocation
	if request.development != nil {
		original := request.development.Original.SelectedValidation
		if original == nil || original.BroadLocation == "ci" || len(original.Constraints) > 0 {
			route = "ci"
		}
	}
	result := value.Map{"profile": request.ValidationProfile, "development_authority": request.development.payload(), "implementation": "local", "repair": "local", "targeted_test": "local", "broad_validation": route, "operations": ids, "project_subprocess_execution": project}
	if gate, ok := servicepolicy.Bound(ctx); ok {
		for _, profile := range clientProfiles() {
			if gate.Repository() == profile.repository {
				result["repository_ci"] = profile.ci
			}
		}
		p, err := gate.Current()
		if err != nil || !p.Permissions["validate"] || p.Validation == "ci" || p.Image == "" {
			result["project_subprocess_execution"] = false
			result["targeted_test"] = "unavailable"
			if p.Validation == "ci" {
				result["broad_validation"] = "ci"
			}
		}
	}
	return result
}

// Tools snapshots controller recipes and their scoped evidence before delivery.
// Both policy and source freshness are checked again immediately before invoking
// an executor. No approval callback or model assertion grants this capability.
func (b *ValidationBroker) Tools(ctx context.Context, request Request) ([]agents.Tool, error) {
	return b.toolsWithSetup(ctx, request, nil)
}
func (b *ValidationBroker) toolsWithSetup(ctx context.Context, request Request, shared *config.SetupInventory) ([]agents.Tool, error) {
	if request.actionGate == nil && (request.DecisionPolicies != nil || request.development != nil) {
		runtime := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Repository: b.Repository, Upstream: b.Upstream}}
		request = runtime.bindActionGate(request, ctx)
	}

	var freezeErr error
	request.DecisionPolicies, freezeErr = policies.Freeze(request.DecisionPolicies)
	if freezeErr != nil {
		return nil, freezeErr
	}

	// Freeze the accepted authority; subsequent caller mutations cannot alter
	// already delivered tool capabilities.
	profile, err := config.DecodeValidationProfile(value.Clone(request.ValidationProfile))
	if err != nil {
		return nil, err
	}
	request.ValidationProfile = profile
	if request.Validation != nil {
		request.Validation, err = config.DecodeValidation(value.Clone(request.Validation))
		if err != nil {
			return nil, err
		}
	}
	if err := b.checkProfile(request, false); err != nil {
		return nil, err
	}
	if shared == nil && len(b.Operations) > 0 && b.Directory != "" {
		inventory, err := b.setupInventory(ctx, request)
		if err != nil {
			return nil, err
		}
		shared = &inventory
	}
	type admitted struct {
		operation   ValidationOperation
		fingerprint string
		recipe      string
		setup       value.Map
	}
	operations := map[string]admitted{}
	for _, op := range b.Operations {
		op.Changes = append(op.Changes[:0:0], op.Changes...)
		op.Paths = append([]string{}, op.Paths...)
		op.Tests = append([]SelectedTest(nil), op.Tests...)
		if _, exists := operations[op.ID]; exists {
			return nil, errors.New("duplicate validation operation identity")
		}
		if err := validateOperation(op, request); err != nil {
			return nil, err
		}
		if err := validateDeclaredEffects(ctx, b.Directory, request, op.Changes); err != nil {
			return nil, err
		}
		capture, err := validationSources(ctx, b.Directory, op)
		if err != nil {
			return nil, err
		}
		if len(capture.Missing) != 0 {
			return nil, errors.New("validation recipe evidence is missing")
		}
		for _, test := range op.Tests {
			found := false
			for _, path := range capture.Files {
				found = found || path == test.Path
			}
			if !found {
				return nil, errors.New("selected test is not captured source evidence")
			}
		}
		setup, err := b.operationSetupFrom(ctx, request, op, shared)
		if err != nil {
			return nil, err
		}
		operations[op.ID] = admitted{op, value.MustDigest(capture), validationRecipe(op), setup}
	}
	ids := make([]string, 0, len(operations))
	for id := range operations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tools := []agents.Tool{{Name: "validation_policy", Description: "Read the controller-selected validation profile, local/CI routing and available recipe IDs. This does not execute or schedule validation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, Execute: func(ctx context.Context, args json.RawMessage) (any, error) {
		if err := b.checkProfile(request, true); err != nil {
			return nil, err
		}
		return validationPolicyStatus(ctx, request, ids, b.GoTests), ctx.Err()
	}}}
	if len(operations) == 0 {
		return tools, nil
	}
	tools = append(tools, agents.Tool{Name: "run_validation", Description: "Run one controller-registered validation recipe. Targeted recipes include necessary compilation. No command or classification may be supplied.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "enum": ids}}, "required": []string{"operation"}, "additionalProperties": false}, Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
		args, err := value.Object(raw)
		if err != nil {
			return nil, err
		}
		id, ok := args["operation"].(string)
		if !ok || len(args) != 1 {
			return nil, errors.New("only a registered validation operation ID is accepted")
		}
		selected, exists := operations[id]
		if !exists {
			return nil, errors.New("unknown validation operation")
		}
		op := selected.operation
		if gate, ok := servicepolicy.Bound(ctx); ok {
			if _, err := isolationImage(gate); err != nil {
				return nil, err
			}
			if op.command == nil || op.Effect == ValidationSourceWrite || op.tool["runner"] != runnerVersion {
				return nil, errors.New("service validation requires an isolated executor")
			}
		} else if op.tool["runner"] == runnerVersion {
			return nil, errors.New("missing service validation authority")
		}
		found := false
		for _, current := range b.Operations {
			if current.ID != op.ID {
				continue
			}
			if found || validationRecipe(current) != selected.recipe || current.Execute == nil {
				return nil, errors.New("validation recipe changed; execution permission needs-refresh")
			}
			found = true
		}
		if !found {
			return nil, errors.New("validation recipe removed; execution permission needs-refresh")
		}
		if request.Role != "implementation" && request.Role != "validation-controller" {
			return nil, errors.New("validation execution requires an implementation assignment")
		}
		if op.Effect == ValidationSourceWrite {
			// Take the lock before checking the evidence the callback will consume.
			lockPath, lockErr := repositoryEditLock(filepath.Join(b.Directory, ".source-effect"))
			if lockErr != nil {
				return nil, lockErr
			}
			unlock, lockErr := storage.Lock(ctx, lockPath)
			if lockErr != nil {
				return nil, lockErr
			}
			defer unlock()
		}
		if err := b.checkProfile(request, op.Kind != TargetedTest); err != nil {
			return nil, err
		}
		if err := admitValidation(request.ValidationProfile, op.Kind); err != nil {
			return nil, err
		}
		if err := checkDevelopmentValidation(ctx, request, op); err != nil {
			return nil, err
		}
		current, err := validationSources(ctx, b.Directory, op)
		if err != nil {
			return nil, err
		}
		if value.MustDigest(current) != selected.fingerprint {
			return nil, errors.New("selected validation evidence changed; execution permission needs-refresh")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		setup, err := b.operationSetup(ctx, request, op)
		if err != nil {
			return nil, err
		}
		if !value.Equal(setup, selected.setup) {
			return nil, errors.New("selected setup requirements or guidance changed; validation permission needs-refresh")
		}
		var result value.Map
		var executeErr error
		if op.Effect == ValidationSourceWrite {
			beforeEffect, err := sourceEffectTree(ctx, b.Directory)
			if err != nil {
				return nil, err
			}
			beforeIndex, err := sourceIndexEvidence(ctx, b.Directory)
			if err != nil {
				return nil, err
			}
			resolved, err := resolveDeclaredEffects(ctx, b.Directory, request, op.Changes)
			if err != nil {
				return nil, err
			}
			action := policies.Action{Boundary: "apply", Changes: resolved.Gated, Evidence: value.MustDigest(value.Map{"recipe": validationRecipe(op), "tree": beforeEffect, "index": beforeIndex, "routes": resolved.Routes})}
			if err = action.Validate(); err != nil {
				return nil, err
			}
			if err = verifyPlannedSources(beforeEffect, resolved.Physical, false); err != nil {
				return nil, err
			}
			if err = checkDecisionAction(ctx, request, nil, action); err != nil {
				return nil, err
			}
			if request.lifecycle != nil && request.sourceEffectObservation == nil {
				return nil, errors.New("source-effect Runtime post-observation authority unavailable")
			}
			store, err := b.executionStore()
			if err != nil {
				return nil, err
			}
			id, err := store.BeginProjectExecution(ctx, request.ID, op.ID, value.Map{"version": 1, "kind": "source-effect", "recipe": validationRecipe(op), "before": value.MustDigest(beforeEffect), "index_before": value.MustDigest(beforeIndex), "action": action, "declared_changes": op.Changes, "physical_changes": resolved.Physical, "routes": resolved.Routes, "profile": value.MustDigest(request.DecisionPolicies)})
			if err != nil {
				return nil, err
			}
			result, executeErr = b.executeProject(ctx, request, op, current)
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			after, observeErr := sourceEffectTree(finishCtx, b.Directory)
			afterIndex, indexErr := sourceIndexEvidence(finishCtx, b.Directory)
			proofErr := errors.Join(observeErr, indexErr, verifySourceEffects(beforeEffect, after, resolved.Physical))
			if indexErr == nil && !value.Equal(beforeIndex, afterIndex) {
				proofErr = errors.Join(proofErr, errors.New("source callback changed Git index/history; preserve observed effects for reconciliation"))
			}
			var runtimeObservation value.Map
			var runtimeErr error
			if request.sourceEffectObservation != nil {
				runtimeObservation, runtimeErr = request.sourceEffectObservation(finishCtx)
			}
			authorityErr := errors.Join(checkActionAuthorities(finishCtx, request, action), b.postValidationAuthority(finishCtx, request, op, selected.setup), runtimeErr)
			uncertain := executeErr != nil || proofErr != nil || authorityErr != nil
			receipt := value.Map{"effect_uncertain": uncertain, "before": value.MustDigest(beforeEffect), "after": value.MustDigest(after), "index_before": value.MustDigest(beforeIndex), "index_after": value.MustDigest(afterIndex), "callback_receipt": result, "authority_current": authorityErr == nil, "runtime_observation": runtimeObservation}
			if failure := errors.Join(executeErr, proofErr, authorityErr); failure != nil {
				receipt["error"] = failure.Error()
			}
			reference, finishErr := store.FinishProjectExecution(finishCtx, request.ID, op.ID, id, receipt)
			if uncertain || finishErr != nil || authorityErr != nil {
				return value.Map{"effect": "uncertain-needs-reconciliation", "effect_uncertain": true, "receipt": result, "execution_receipt": reference}, errors.Join(executeErr, proofErr, finishErr, authorityErr)
			}
			result = value.Merge(result, value.Map{})
			result["execution_receipt"] = reference
			return result, executeErr
		} else {
			result, executeErr = b.executeProject(ctx, request, op, current)
		}

		if err := b.postValidationAuthority(ctx, request, op, selected.setup); err != nil {
			return result, errors.Join(executeErr, err)
		}
		return result, executeErr
	}})
	return tools, nil
}

func (b *ValidationBroker) setupInventory(ctx context.Context, request Request) (config.SetupInventory, error) {
	return b.Config.InspectGoverningSetup(ctx, b.Directory, b.Repository, b.Upstream, request.Validation)
}
func (b *ValidationBroker) operationSetup(ctx context.Context, request Request, op ValidationOperation) (value.Map, error) {
	return b.operationSetupFrom(ctx, request, op, nil)
}
func (b *ValidationBroker) operationSetupFrom(ctx context.Context, request Request, op ValidationOperation, shared *config.SetupInventory) (value.Map, error) {
	if b.Directory == "" {
		return nil, nil
	}
	if shared == nil {
		inventory, err := b.setupInventory(ctx, request)
		if err != nil {
			return nil, err
		}
		shared = &inventory
	}
	paths := sourcePaths(request)
	if len(op.Paths) > 0 {
		paths = &op.Paths
	}
	return setupProjection(ctx, *shared, b.Directory, request, paths, false)
}

// Source effects account for every applicable validation/setup observation before
// finalizing the immutable disposition. Ordinary read/test recipes use the same
// authority checks without being reclassified as source-writing operations.
func (b *ValidationBroker) postValidationAuthority(ctx context.Context, request Request, op ValidationOperation, setup value.Map) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := errors.Join(b.checkProfile(request, op.Kind != TargetedTest), checkDevelopmentValidation(ctx, request, op)); err != nil {
		return err
	}
	after, err := b.operationSetup(ctx, request, op)
	if err != nil {
		return err
	}
	if !value.Equal(after, setup) {
		return errors.New("selected setup changed during validation execution; needs-refresh")
	}
	return ctx.Err()
}
