package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type decisionActionBoundary struct {
	control          *tasks.Workflow
	resolver         policies.Resolver
	originalResolver *policies.Resolver
	resourceError    error
	evidence         func(context.Context, Request) (string, error)
}

func (r *Runtime) bindActionGate(request Request, contexts ...context.Context) Request {
	ctx := context.Background()
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	var control *tasks.Workflow
	if r.Engine != nil {
		control = r.Engine.Lifecycle
		inherited, _ := ctx.Value(integrationContextKey{}).([]integrationUse)
		request.integrationUses = mergeIntegrationUses(request.integrationUses, inherited)
		request.integrationBroker = r.Engine.Integrations
	}
	resolver, resourceErr := r.policyResolver().PinResources(ctx, control, request.DecisionPolicies)
	var originalResolver *policies.Resolver
	if a := request.development; a != nil {
		pinned, err := a.Resolver.PinResources(ctx, a.Control, a.Original.SelectedPolicies)
		originalResolver = &pinned
		resourceErr = errors.Join(resourceErr, err)
	}
	request.actionGate = &decisionActionBoundary{control: control, resolver: resolver, originalResolver: originalResolver, resourceError: resourceErr, evidence: func(ctx context.Context, request Request) (string, error) {
		if resourceErr != nil {
			return "", resourceErr
		}
		if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
			return "", err
		}
		// Assessing the original request and consuming its prepared editing leaf
		// must use the same selected inputs without mutating either request.
		var err error
		request, err = bindStageInputs(request)
		if err != nil {
			return "", err
		}
		request, err = ResolveRole(request)
		if err != nil {
			return "", err
		}
		// Re-resolve only the consumed selection. The delivered projection is an
		// immutable assignment input, not proof that its knowledge remains current.
		if consumed, exists := request.Inputs["repository_decisions"]; exists {
			if r.Engine == nil {
				return "", errors.New("current consumed decision context authority unavailable")
			}
			fresh, err := r.selectDecisionContext(ctx, request)
			if err != nil {
				return "", err
			}
			if !value.Equal(value.Obj(consumed)["selection_fingerprint"], value.Obj(fresh.Inputs["repository_decisions"])["selection_fingerprint"]) {
				return "", errors.New("consumed repository decision/knowledge selection changed before action; needs-refresh")
			}
		}
		evidence := value.Map{"inputs": request.Inputs, "invocation": request.Invocation, "role": request.Role, "contract": request.Contract}
		if r.Engine != nil {
			assignment, err := r.Engine.policyAssignment(request)
			if err != nil {
				return "", err
			}
			evidence["assignment"] = assignment
		}
		sources, err := actionSourceEvidence(ctx, r.Directory, request)
		if err != nil {
			return "", err
		}
		if request.actionSources != nil {
			sources, err = request.actionSources(ctx, sources)
			if err != nil {
				return "", err
			}
		}
		evidence["sources"] = sources
		return value.MustDigest(evidence), nil
	}}
	return request
}
func checkDecisionAction(ctx context.Context, request Request, paths []string, action policies.Action) error {
	if err := servicepolicy.Local(ctx, action.Boundary); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := action.Validate(); err != nil {
		return err
	}
	if request.actionGate == nil || request.DecisionPolicies == nil && request.development == nil {
		if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
			return err
		}
	}
	if request.DecisionPolicies == nil && request.development == nil {
		return nil
	}
	if action.Changes == nil && paths != nil {
		action.Paths = append([]string{}, paths...)
	}
	g := request.actionGate
	if g == nil {
		c := policyWriteContext(request, paths)
		if action.Changes != nil {
			if paths == nil {
				c.Paths = []string{}
				for _, change := range action.Changes {
					c.Paths = append(c.Paths, change.Endpoints()...)
				}
			}
			c.ChangeKinds = []string{}
			for _, change := range action.Changes {
				c.ChangeKinds = append(c.ChangeKinds, change.Kinds()...)
			}
		}
		return errors.Join(policies.CheckWrite(request.DecisionPolicies, c), checkDevelopmentWrite(ctx, request, paths, false))
	}
	evidence, err := g.evidence(ctx, request)
	if err != nil {
		return err
	}
	action.Evidence = value.MustDigest(value.Map{"effect": action.Evidence, "consumed": evidence})
	c := policyWriteContext(request, paths)
	c.Evidence = evidence
	if action.Boundary == "apply" && len(action.Changes) == 1 {
		action = withWriteAliases(action, paths)
	} else if len(paths) > 0 && action.Changes != nil {
		original := append([]policies.Change{}, action.Changes...)
		for _, path := range paths {
			found := false
			for _, change := range action.Changes {
				found = found || change.Path == path || change.PreviousPath == path
			}
			if !found && len(original) > 0 {
				copy := original[0]
				copy.Path = path
				action.Changes = append(action.Changes, copy)
			}
		}
	}
	if err = policies.CheckAction(ctx, g.control, request.DecisionPolicies, g.resolver, c, action); err != nil {
		return err
	}
	if a := request.development; a != nil {
		if a.Current == nil {
			return errors.New("original development authority unavailable")
		}
		if err = a.Current(ctx); err != nil {
			return err
		}
		original := a.request(request)
		c = policyWriteContext(original, paths)
		c.Evidence = evidence
		if err = policies.CheckAction(ctx, a.Control, a.Original.SelectedPolicies, *g.originalResolver, c, action); err != nil {
			return err
		}
	}
	return nil
}

// CheckDecisionAction is the real consumption contract for controller effects.
// Callers derive current changes themselves and call immediately before effect;
// a successful preparation is never a reusable execution capability.
func (r *Runtime) CheckDecisionAction(ctx context.Context, request Request, action policies.Action) error {
	var err error
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		return err
	}
	request = r.bindActionGate(request, ctx)
	return checkDecisionAction(ctx, request, nil, action)
}

type writeArguments struct {
	Path, Content string
	Expected      string `json:"expected_sha256"`
}

// A single write can have logical and physical names. Bind both to the same
// change in the independent assessment and the subsequent write gate.
func withWriteAliases(action policies.Action, paths []string) policies.Action {
	change := action.Changes[0]
	for _, path := range paths {
		if !slices.Contains(change.Endpoints(), path) {
			change.Aliases = append(slices.Clone(change.Aliases), path)
		}
	}
	action.Changes = []policies.Change{change}
	return action
}

func writeDecisionAction(path string, args writeArguments) (policies.Action, error) {
	before, mode, err := storage.ReadRegular(path, 8<<20)
	kind := "modify"
	if errors.Is(err, os.ErrNotExist) {
		kind = "add"
		mode = 0644
		if args.Expected != "" {
			return policies.Action{}, errors.New("source no longer exists")
		}
	} else if err != nil {
		return policies.Action{}, err
	} else if args.Expected == "" || value.Hash(before) != args.Expected {
		return policies.Action{}, errors.New("source changed since read")
	}
	change := policies.Change{Path: filepath.ToSlash(filepath.Clean(args.Path)), Kind: kind, After: value.Hash([]byte(args.Content)), AfterMode: uint32(mode)}
	if kind != "add" {
		change.Before = value.Hash(before)
		change.BeforeMode = uint32(mode)
	}
	return policies.Action{Boundary: "apply", Changes: []policies.Change{change}, Evidence: value.MustDigest(value.Map{"path": path, "expected": args.Expected})}, nil
}

// Post-effect observation checks governing authority without pretending that the
// newly applied bytes are the old pre-effect scope approved by the human.
func checkActionAuthorities(ctx context.Context, request Request, action policies.Action) error {
	g := request.actionGate
	if g == nil {
		return nil
	}
	paths := action.Paths
	kinds := []string(nil)
	if action.Changes != nil {
		paths = []string{}
		kinds = []string{}
		for _, change := range action.Effects() {
			paths = append(paths, change.Endpoints()...)
			kinds = append(kinds, change.Kinds()...)
		}
	}
	c := policyWriteContext(request, paths)
	c.ChangeKinds = kinds
	if request.DecisionPolicies != nil {
		if err := policies.CheckAdmission(ctx, g.control, request.DecisionPolicies, g.resolver, c); err != nil {
			return err
		}
	}
	if a := request.development; a != nil {
		if a.Current == nil {
			return errors.New("original development authority unavailable")
		}
		if err := a.Current(ctx); err != nil {
			return err
		}
		original := a.request(request)
		c = policyWriteContext(original, paths)
		c.ChangeKinds = kinds
		if a.Original.SelectedPolicies != nil {
			return policies.CheckAdmission(ctx, a.Control, a.Original.SelectedPolicies, *g.originalResolver, c)
		}
	}
	return nil
}

func actionSourceEvidence(ctx context.Context, directory string, request Request) (any, error) {
	if paths := sourcePaths(request); paths != nil {
		return tasks.CaptureSelectedSources(ctx, directory, *paths, nil)
	}
	return tasks.ContinuationResourceContext(ctx, directory)
}

// prepareActionTransition preserves exact original source-bound answers across
// the controller's own multi-path integration. Current policy/source routes and
// answer originals are consumed again at every effect; models cannot obtain it.
func prepareActionTransition(ctx context.Context, request Request, action policies.Action, observedChanges ...[]policies.Change) (func(context.Context) error, error) {
	g := request.actionGate
	if g == nil {
		return nil, errors.New("transition requires prepared controller authority")
	}
	evidence, err := g.evidence(ctx, request)
	if err != nil {
		return nil, err
	}
	action.Evidence = value.MustDigest(value.Map{"effect": action.Evidence, "consumed": evidence})
	c := policyWriteContext(request, nil)
	c.Evidence = evidence
	effects := action.Changes
	if len(observedChanges) > 0 {
		effects = observedChanges[0]
	}
	token, err := policies.PrepareActionTransitionWithEffects(ctx, g.control, request.DecisionPolicies, g.resolver, c, action, effects)
	if err != nil {
		return nil, err
	}
	originalSources, err := actionSourceEvidence(ctx, g.resolver.Directory, request)
	if err != nil {
		return nil, err
	}
	before, err := sourceEffectTree(ctx, g.resolver.Directory)
	if err != nil {
		return nil, err
	}
	request.actionSources = func(call context.Context, _ any) (any, error) {
		current, err := sourceEffectTree(call, g.resolver.Directory)
		if err != nil {
			return nil, err
		}
		allowed := map[string]bool{}
		for _, c := range effects {
			for _, path := range c.Endpoints() {
				allowed[path] = true
			}
			for parent := filepath.ToSlash(filepath.Dir(c.Path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
				if _, exists := before.Resources[parent]; !exists || integrationRemovedDirectory(parent, before.Resources[parent], effects) {
					allowed[parent] = true
				}
			}
		}
		all := map[string]bool{}
		for path := range before.Resources {
			all[path] = true
		}
		for path := range current.Resources {
			all[path] = true
		}
		for path := range all {
			if value.Equal(before.Resources[path], current.Resources[path]) {
				continue
			}
			if !allowed[path] {
				return nil, errors.New("consumed source changed outside authorized transition")
			}
			expected := any(value.Map{"kind": "directory", "mode": uint32(0755)})
			for _, c := range effects {
				if c.PreviousPath == path && c.Kind == "rename" {
					// A later effect may supply a replacement at this path.
					expected = nil
				}
				if c.Path == path {
					if c.After == "" {
						expected = nil
					} else {
						expected = value.Map{"kind": "file", "sha256": c.After, "mode": c.AfterMode}
					}
					break
				}
			}
			if !value.Equal(expected, current.Resources[path]) && !integrationTopologyResource(path, before.Resources[path], current.Resources[path], effects) {
				return nil, errors.New("source differs from authorized transition postimage")
			}
		}
		return originalSources, nil
	}
	var original *policies.ActionTransition
	if a := request.development; a != nil {
		if err = a.Current(ctx); err != nil {
			return nil, err
		}
		c = policyWriteContext(a.request(request), nil)
		c.Evidence = evidence
		original, err = policies.PrepareActionTransitionWithEffects(ctx, a.Control, a.Original.SelectedPolicies, *g.originalResolver, c, action, effects)
		if err != nil {
			return nil, err
		}
	}
	return func(call context.Context) error {
		current, err := g.evidence(call, request)
		if err != nil {
			return err
		}
		if current != evidence {
			return errors.New("selected action evidence changed during transition; needs-refresh")
		}
		if request.development != nil {
			if err := request.development.Current(call); err != nil {
				return err
			}
		}
		if err := token.Consume(call); err != nil {
			return err
		}
		if original != nil {
			return original.Consume(call)
		}
		return nil
	}, nil
}

// Structural transitions are derived from the same exact file endpoints. The
// workspace separately pins original inodes and inventories and records its own
// directory effects. This capability only recognizes their bounded intermediate
// absence or planned directory postimage; other resources remain exact.
func integrationRemovedDirectory(path string, before any, effects []policies.Change) bool {
	if value.Obj(before)["kind"] != "directory" {
		return false
	}
	for _, effect := range effects {
		if effect.Before == "" && effect.After != "" && strings.HasPrefix(path+"/", effect.Path+"/") {
			return true
		}
	}
	return false
}
func integrationTopologyResource(path string, before, current any, effects []policies.Change) bool {
	if integrationRemovedDirectory(path, before, effects) && current == nil {
		return true
	}
	for _, effect := range effects {
		if effect.Path != path {
			continue
		}
		if effect.After == "" {
			for _, child := range effects {
				if child.Before == "" && child.After != "" && strings.HasPrefix(child.Path, path+"/") {
					return current == nil || value.Equal(current, value.Map{"kind": "directory", "mode": uint32(0755)})
				}
			}
		}
		if effect.Before == "" && effect.After != "" && value.Obj(before)["kind"] == "directory" && current == nil {
			return true
		}
	}
	return false
}
