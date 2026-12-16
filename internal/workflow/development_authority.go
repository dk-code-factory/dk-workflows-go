package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// developmentAuthority is a private reference to original admission, never an
// input-supplied profile or a replacement admission in the later PR lifecycle.
// Original and later constraints retain their own controls and source identities.
type developmentAuthority struct {
	Evidence string
	ID       string
	Original plugin.Input
	Control  *tasks.Workflow
	Resolver policies.Resolver
	Current  func(context.Context) error
}

// The original controller may reassess its issue after association. Its own
// repository comparison cannot consume the PR proof it is currently replacing.
// The private stage flag is never supplied by native input or ordinary PR work.
func (r *Runtime) originalComparisonRuntime(request Request) *Runtime {
	if !request.originalComparison || r.PR == "" && r.Repository == r.developmentRepository() {
		return nil
	}
	original := *r
	original.PR, original.Repository = "", r.developmentRepository()
	return &original
}

func (r *Runtime) attachDevelopment(ctx context.Context, request Request) (Request, error) {
	if request.development != nil {
		if request.development.Current == nil {
			return request, errors.New("original development authority unavailable")
		}
		return request, request.development.Current(ctx)
	}
	if r.PR == "" {
		return request, nil
	}
	evidence, err := r.DevelopmentAlternatives(ctx)
	if err != nil || evidence == nil {
		return request, err
	}
	locations := r.Locations
	if locations.Home == "" && locations.Env == nil && r.Engine != nil {
		locations = r.Engine.Config.Locations
	}
	id := value.String(value.Obj(evidence["origin"])["request"])
	original, err := plugin.RetainedDevelopmentAuthority(ctx, locations, id)
	if err != nil {
		return request, err
	}
	control, err := tasks.OpenWorkflow(locations, id, r.Directory)
	if err != nil {
		return request, err
	}
	request.development = &developmentAuthority{Evidence: value.MustDigest(evidence), ID: id, Original: original, Control: control, Resolver: policies.Resolver{Locations: locations, Repository: original.SelectedDevelopment.Repository, Upstream: original.SelectedDevelopment.Upstream, Directory: r.Directory}}
	authority := request.development
	authority.Current = func(ctx context.Context) error {
		if err := plugin.CheckDevelopmentIterationStop(ctx, authority.Control, authority.ID, authority.Original); err != nil {
			return err
		}
		current, err := r.DevelopmentAlternatives(ctx)
		if err != nil {
			return err
		}
		if current == nil || value.MustDigest(current) != authority.Evidence {
			return errors.New("consumed development alternatives changed; assignment needs-refresh")
		}
		fresh, err := plugin.RetainedDevelopmentAuthority(ctx, locations, id)
		if err != nil {
			return err
		}
		if !value.Equal(fresh.SelectedPolicies, authority.Original.SelectedPolicies) || !value.Equal(fresh.SelectedValidation, authority.Original.SelectedValidation) {
			return errors.New("original development authority changed; preserve accepted admission")
		}
		return nil
	}
	request = request.withControllerEvidence("development_alternatives", evidence)
	return request, nil
}
func (a *developmentAuthority) payload() value.Map {
	if a == nil {
		return nil
	}
	return value.Map{"request": a.ID, "alternatives_evidence": a.Evidence, "decision_policy_profile": a.Original.SelectedPolicies, "validation": a.Original.Validation, "validation_profile": a.Original.SelectedValidation}
}
func (a *developmentAuthority) request(request Request) Request {
	root := request.policyRoot
	if root == "" {
		root, _, _ = strings.Cut(request.ID, "/")
	}
	origins := append(append([]string{}, request.policyOrigins...), request.ID)
	request.policyRoot, request.policyOrigins = a.ID, nil
	for _, origin := range origins {
		if origin == root {
			request.policyOrigins = appendPolicyOrigins(request.policyOrigins, a.ID)
		} else if strings.HasPrefix(origin, root+"/") {
			request.policyOrigins = appendPolicyOrigins(request.policyOrigins, a.ID+strings.TrimPrefix(origin, root))
		}
	}
	request.DecisionPolicies, request.development = a.Original.SelectedPolicies, nil
	return request
}
func (e *Engine) checkDevelopmentPolicies(ctx context.Context, request Request, clarify bool, selected *[]policies.Clarification) error {
	a := request.development
	if a == nil {
		return nil
	}
	if a.Current == nil {
		return errors.New("original development authority unavailable")
	}
	if err := a.Current(ctx); err != nil {
		return err
	}
	original := a.request(request)
	engine := *e
	engine.Lifecycle = a.Control
	// Current leaf source evidence determines applicability, while original
	// source/profile/control identity remains unchanged.
	return engine.checkPolicyProfile(ctx, original, clarify, selected, a.Resolver)
}
func checkDevelopmentWrite(ctx context.Context, request Request, paths []string, sources bool) error {
	a := request.development
	if a == nil {
		return nil
	}
	if a.Current == nil {
		return errors.New("original development authority unavailable")
	}
	if err := a.Current(ctx); err != nil {
		return err
	}
	c := policyWriteContext(a.request(request), paths)
	if sources {
		return policies.CheckWriteSources(a.Original.SelectedPolicies, a.Resolver, c)
	}
	return policies.CheckWrite(a.Original.SelectedPolicies, c)
}
func (a *developmentAuthority) checkValidation(broad bool) error {
	if a == nil {
		return nil
	}
	p := a.Original.SelectedValidation
	if err := p.Validate(); err != nil {
		return err
	}
	loader := config.Loader{Locations: a.Resolver.Locations}
	if broad {
		return loader.CheckValidation(p, a.Original.Validation)
	}
	current, err := loader.Validation(a.Resolver.Repository, a.Resolver.Upstream, a.Original.Validation)
	if err != nil {
		return err
	}
	if !value.Equal(current.TargetedTests, p.TargetedTests) || current.TestProvenance != p.TestProvenance {
		return errors.New("original development selected-test policy changed; needs-refresh")
	}
	return nil
}
func checkDevelopmentValidation(ctx context.Context, request Request, operation ValidationOperation) error {
	kind := operation.Kind
	a := request.development
	if a == nil {
		return nil
	}
	if a.Current == nil {
		return errors.New("original development authority unavailable")
	}
	if err := a.Current(ctx); err != nil {
		return err
	}
	if err := a.checkValidation(kind != TargetedTest); err != nil {
		return err
	}
	if err := admitValidation(a.Original.SelectedValidation, kind); err != nil {
		return err
	}
	if kind == TargetedTest && a.Original.SelectedValidation.TargetedTests != nil {
		for _, test := range operation.Tests {
			found := false
			for _, original := range a.Original.SelectedValidation.TargetedTests {
				found = found || test.Path == original.Path && test.Name == original.Name
			}
			if !found {
				return errors.New("validation selection differs from original development authority")
			}
		}
	}
	return nil
}
