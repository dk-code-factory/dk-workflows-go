package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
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
		if paths := sourcePaths(request); paths != nil {
			selected, err := tasks.CaptureSelectedSources(ctx, r.Directory, *paths, nil)
			if err != nil {
				return "", err
			}
			evidence["sources"] = selected
		} else {
			selected, err := tasks.ContinuationResourceContext(ctx, r.Directory)
			if err != nil {
				return "", err
			}
			evidence["sources"] = selected
		}
		return value.MustDigest(evidence), nil
	}}
	return request
}
func checkDecisionAction(ctx context.Context, request Request, paths []string, action policies.Action) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := action.Validate(); err != nil {
		return err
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
	// Aliases participate in exact path applicability without inventing another
	// effect. Physical and logical endpoint identities remain in the evidence.
	if len(paths) > 0 && action.Changes != nil {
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
		for _, change := range action.Changes {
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
