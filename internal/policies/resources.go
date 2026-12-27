package policies

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type resourcePaths struct {
	Paths      []decisions.Selector `json:"paths"`
	Exclusions []decisions.Selector `json:"exclusions"`
	Modes      []string             `json:"modes"`
}

// ResourceObservation is a controller-derived selector identity pin, kept in the
// existing policy control. It conveys scope/evidence, never action permission.
type ResourceObservation struct {
	Version int               `json:"version"`
	Scopes  []resourcePaths   `json:"scopes"`
	Routes  map[string]string `json:"routes"`
}

// ResourceAuthority anchors the expected established observations separately
// from their optional payload map, inside the same retained policy control.
type ResourceAuthority struct {
	Version int               `json:"version"`
	Pins    map[string]string `json:"pins"`
}

func (o ResourceObservation) validate() error {
	if o.Version != 1 || len(o.Scopes) == 0 || len(o.Scopes) > 2 || o.Routes == nil {
		return errors.New("damaged policy resource observation")
	}
	raw, err := value.Canonical(o)
	if err != nil || len(raw) > 16<<10 {
		return errors.New("policy resource observation exceeds governing evidence bound")
	}
	for _, scope := range o.Scopes {
		p := Policy{ID: "resource", Source: Source{Kind: "request", Quote: "Resource scope"}, Instruction: "Resource scope", Interpretation: "structured", Scope: Scope{Paths: scope.Paths, Exclusions: scope.Exclusions, Modes: scope.Modes}}
		if err := p.Validate(); err != nil {
			return err
		}
	}
	for logical, physical := range o.Routes {
		if err := preferences.RelativePath(logical, true); err != nil {
			return err
		}
		if err := preferences.RelativePath(physical, true); err != nil {
			return err
		}
	}
	return nil
}
func (r Resolver) resourceObservation(ctx context.Context, b Binding) (ResourceObservation, error) {
	observation := ResourceObservation{Version: 1, Scopes: []resourcePaths{}, Routes: map[string]string{}}
	if r.Directory == "" {
		return observation, nil
	}
	candidates := []Policy{b.Policy}
	if b.Policy.Source.Kind == "preference" {
		if rec, err := r.preferenceRecord(b.Policy.Source.ID); err == nil {
			candidates = append(candidates, preferenceScope(b.Policy, rec))
		}
	}
	for _, p := range candidates {
		scope := resourcePaths{Modes: p.Scope.Modes}
		var err error
		scope.Paths, err = r.resolveSelectors(ctx, p.Scope.Paths, observation.Routes)
		if err != nil {
			return observation, err
		}
		scope.Exclusions, err = r.resolveSelectors(ctx, p.Scope.Exclusions, observation.Routes)
		if err != nil {
			return observation, err
		}
		duplicate := false
		for _, existing := range observation.Scopes {
			duplicate = duplicate || value.Equal(existing, scope)
		}
		if !duplicate {
			observation.Scopes = append(observation.Scopes, scope)
		}
	}
	return observation, observation.validate()
}
func (r Resolver) resolveResource(name string) (string, error) {
	root, err := filepath.EvalSymlinks(r.Directory)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(root, filepath.FromSlash(name))
	physical, err := storage.ResolveExisting(candidate)
	// A bounded selector can name a future child of an ordinary file. Resolve
	// the existing ancestor, retaining the suffix and every alias check; this
	// establishes a route, never permission to replace that parent.
	if storage.IsNotDirectory(err) {
		probe := filepath.Dir(candidate)
		for {
			resolved, e := storage.ResolveExisting(probe)
			if e == nil {
				suffix, re := filepath.Rel(probe, candidate)
				if re != nil {
					return "", re
				}
				physical = filepath.Join(resolved, suffix)
				err = nil
				break
			}
			if !storage.IsNotDirectory(e) {
				return "", e
			}
			next := filepath.Dir(probe)
			if next == probe {
				return "", e
			}
			probe = next
		}
	}
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, physical)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("policy selector resolves outside source root")
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == ".git" {
			return "", errors.New("policy selector resolves into Git administration")
		}
	}
	return filepath.ToSlash(relative), nil
}
func (r Resolver) resolveSelectors(ctx context.Context, selectors []decisions.Selector, routes map[string]string) ([]decisions.Selector, error) {
	if selectors == nil {
		return nil, nil
	}
	result := []decisions.Selector{}
	seen := map[string]bool{}
	add := func(s decisions.Selector) {
		key := s.Kind + ":" + s.Path
		if !seen[key] {
			seen[key] = true
			result = append(result, s)
		}
	}
	for _, s := range selectors {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		add(s)
		if s.Kind != "glob" || !strings.ContainsAny(s.Path, "*?[") {
			physical, err := r.resolveResource(s.Path)
			if err != nil {
				return nil, err
			}
			routes[s.Path] = physical
			if physical != "." || s.Kind == "directory" {
				add(decisions.Selector{Kind: s.Kind, Path: physical})
			}
			continue
		}
		parts := strings.Split(s.Path, "/")
		n := 0
		for n < len(parts) && !strings.ContainsAny(parts[n], "*?[") {
			n++
		}
		prefix := strings.Join(parts[:n], "/")
		var selected tasks.SelectedSources
		var err error
		if prefix == "" {
			selected, err = tasks.SelectSourceTreeRoutes(ctx, r.Directory)
		} else {
			selected, err = tasks.SelectSourcePaths(ctx, r.Directory, []string{prefix})
			if storage.IsNotDirectory(err) {
				// Only a blocked literal prefix can describe a future route.
				// A failure inside an existing selector tree remains an error.
				if _, statErr := os.Lstat(filepath.Join(r.Directory, filepath.FromSlash(prefix))); storage.IsNotDirectory(statErr) {
					physical, resolveErr := r.resolveResource(prefix)
					if resolveErr != nil {
						return nil, resolveErr
					}
					routes[prefix] = physical
					add(decisions.Selector{Kind: "glob", Path: filepath.ToSlash(filepath.Join(physical, strings.Join(parts[n:], "/")))})
					continue
				}
			}
		}
		if err != nil {
			return nil, err
		}
		if prefix != "" {
			physical := value.String(selected.Routes[prefix])
			if physical == "" {
				return nil, errors.New("policy glob prefix route unavailable")
			}
			routes[prefix] = physical
			add(decisions.Selector{Kind: "glob", Path: filepath.ToSlash(filepath.Join(physical, strings.Join(parts[n:], "/")))})
		}
		names := []string{}
		for logical := range selected.Routes {
			names = append(names, logical)
		}
		sort.Strings(names)
		for _, logical := range names {
			own, err := os.Lstat(filepath.Join(r.Directory, filepath.FromSlash(logical)))
			if os.IsNotExist(err) && value.Obj(selected.Resources[logical])["kind"] == "missing" {
				// The selector walker already resolved this hypothetical path
				// through existing parents. Its route stays meaningful when an
				// ordinary necessary directory is subsequently created.
				continue
			}
			if err != nil {
				return nil, err
			}
			// Ordinary file membership is not selector-route identity. Observe
			// only actual link boundaries, so legitimate adds/deletes preserve
			// the same policy projection and unrelated leaves remain reusable.
			if own.Mode()&os.ModeSymlink == 0 {
				continue
			}
			physical := value.String(selected.Routes[logical])
			if logical == physical {
				continue
			}
			if preferences.Matches(value.Map{"type": "glob", "path": s.Path}, logical) {
				routes[logical] = physical
				add(decisions.Selector{Kind: "file", Path: physical})
			}
			if value.Obj(selected.Resources[logical])["kind"] != "directory" {
				continue
			}
			for i := 1; i <= len(parts); i++ {
				// A recursive wildcard can keep matching below the link, even
				// if it already consumed the entire logical prefix.
				suffix := i
				if parts[i-1] == "**" {
					suffix--
				} else if i == len(parts) {
					break
				}
				if preferences.Matches(value.Map{"type": "glob", "path": strings.Join(parts[:i], "/")}, logical) {
					routes[logical] = physical
					add(decisions.Selector{Kind: "glob", Path: filepath.ToSlash(filepath.Join(physical, strings.Join(parts[suffix:], "/")))})
				}
			}
		}
	}
	return result, nil
}
func resourceMatches(b Binding, c Context, observation ResourceObservation) bool {
	if len(observation.Scopes) == 0 {
		return Matches(b.Policy, c)
	}
	for _, s := range observation.Scopes {
		p := b.Policy
		p.Scope.Paths = s.Paths
		p.Scope.Exclusions = s.Exclusions
		p.Scope.Modes = s.Modes
		if Matches(p, c) {
			return true
		}
	}
	return false
}
func (r Resolver) resourceRelevant(b Binding, c Context) (bool, error) {
	// Other deterministic dimensions can exclude work without consuming routes.
	dimension := b.Policy
	dimension.Scope.Paths = nil
	dimension.Scope.Exclusions = nil
	if !Matches(dimension, c) {
		if b.Policy.Source.Kind != "preference" {
			return false, nil
		}
		// A current preference may broaden admitted modes. Only a known
		// exclusion from both source scopes can avoid consuming its routes.
		record, err := r.preferenceRecord(b.Policy.Source.ID)
		if err != nil {
			return false, err
		}
		currentDimension := preferenceScope(dimension, record)
		currentDimension.Scope.Paths, currentDimension.Scope.Exclusions = nil, nil
		if !Matches(currentDimension, c) {
			return false, nil
		}
	}
	current, err := r.resourceObservation(r.resourceCallContext(), b)
	old, exists := r.resourcePins[b.Policy.ID]
	if err != nil {
		return false, err
	}
	relevant := resourceMatches(b, c, current)
	if exists && !value.Equal(old, current) && (relevant || resourceMatches(b, c, old)) {
		return false, errors.New("accepted policy selector resource routes changed; needs-refresh")
	}
	if exists {
		relevant = relevant || resourceMatches(b, c, old)
	}
	return relevant, nil
}
func (r Resolver) scopedResourceContext(b Binding, c Context) (Context, error) {
	scope := scopedActionContext(b.Policy, c)
	// Observations come only from this current controller read, never caller-
	// supplied classifications or an intended effect's remote/blob identities.
	scope.ObservedSources = nil
	if r.Directory == "" {
		return scope, nil
	}
	if c.Boundary != "" {
		var err error
		scope.ObservedSources, err = r.observeActionSources(c)
		if err != nil {
			return scope, err
		}
		if r.actionTransition != nil {
			scope.ObservedSources, err = r.actionTransition.observed(b, scope.ObservedSources)
			if err != nil {
				return scope, err
			}
		}
	}
	current, err := r.resourceObservation(r.resourceCallContext(), b)
	if err != nil {
		return scope, err
	}
	scope.Evidence = value.MustDigest(value.Map{"consumed": scope.Evidence, "policy_resources": current})
	return scope, nil
}

// AssessmentActionScope uses the same current resource proof as actual gates.
func (r Resolver) AssessmentActionScope(ctx context.Context, w *tasks.Workflow, c Context, a Action, b Binding) (string, error) {
	r.resourceContext = ctx
	if err := a.Validate(); err != nil {
		return "", err
	}
	state, err := ReadReportState(ctx, w, false)
	if err != nil {
		return "", err
	}
	if state.Profile.Repository != r.Identity() {
		return "", errors.New("assessment policy repository changed")
	}
	if err = r.retainedResourcePins(state); err != nil {
		return "", err
	}
	found := false
	for _, admitted := range state.Profile.Bindings {
		found = found || value.Equal(admitted, b)
	}
	if !found {
		return "", errors.New("assessment binding differs from retained authority")
	}
	if err = r.Current(state.Profile.Request, b); err != nil {
		return "", err
	}
	current := actionContext(c, a)
	if relevant, err := actionRelevant(r, b, current); err != nil {
		return "", err
	} else if !relevant {
		return "", errors.New("assessment outside selected scope")
	}
	scope, err := r.retainedActionScope(state, b, current)
	if err != nil {
		return "", err
	}
	return value.MustDigest(scope), nil
}

// Only an exact existing version0 question or attributable assessment can select
// the base-era scope representation. New proposals retain observed scopes. This
// is comparison with immutable history, never observation backfill or migration.
func (r Resolver) retainedActionScope(s *State, b Binding, c Context) (Context, error) {
	scope, err := r.scopedResourceContext(b, c)
	if err != nil || s.Version != 0 || scope.ObservedSources == nil {
		return scope, err
	}
	legacy := scope
	legacy.ObservedSources = nil
	if q, ok := s.Questions[questionID(b.Policy.ID, governing(b), legacy)]; ok && q.Purpose == "action" && q.Scope.ObservedSources == nil && value.Equal(q.Scope, legacy) {
		return legacy, r.checkLegacyApplySources(legacy)
	}
	if a, ok := s.Assessments[assessmentKey(b.Policy.ID, legacy)]; ok {
		if a.Governing != governing(b) || a.Scope != value.MustDigest(legacy) {
			return scope, errors.New("legacy assessment lost original action authority")
		}
		if err := validateAssessmentProof(r.resourceCallContext(), r, a); err != nil {
			return scope, err
		}
		return legacy, r.checkLegacyApplySources(legacy)
	}
	return scope, nil
}

// A selector skipped during admission can become observable before its
// first action question. Retain that exact observation, never a reconstruction
// of resources for an older question or assessment.
func (r Resolver) pinQuestionResources(s *State, b Binding, action, scope Context) error {
	id := b.Policy.ID
	if _, exists := s.Resources[id]; exists || r.Directory == "" {
		return nil
	}
	if s.ResourceAuthority == nil && (s.Version == 0 || len(s.Resources)+len(s.Assessments)+len(s.Questions) > 0) {
		return nil
	}
	for _, q := range s.Questions {
		if q.Policy == id && q.Purpose == "action" {
			return nil
		}
	}
	for _, a := range s.Assessments {
		if a.Policy == id {
			return nil
		}
	}
	observation, err := r.resourceObservation(r.resourceCallContext(), b)
	if err != nil {
		return err
	}
	if scope.Evidence != value.MustDigest(value.Map{"consumed": action.Evidence, "policy_resources": observation}) {
		return errors.New("policy selector changed during question creation; needs-refresh")
	}
	if s.ResourceAuthority == nil {
		s.ResourceAuthority = &ResourceAuthority{Version: 1, Pins: map[string]string{}}
	}
	if s.Resources == nil {
		s.Resources = map[string]ResourceObservation{}
	}
	s.Resources[id] = observation
	s.ResourceAuthority.Pins[id] = value.MustDigest(observation)
	return nil
}

// PinResources retains the first admitted observation without replacing original
// policy/profile records or task/native histories. Current scope is always read
// again; relevant movement of either accepted or current routes is restrictive.
func (r Resolver) PinResources(ctx context.Context, w *tasks.Workflow, p *Profile) (Resolver, error) {
	r.resourceContext = ctx
	if p == nil || r.Directory == "" {
		return r, nil
	}
	current := map[string]ResourceObservation{}
	for _, b := range p.Bindings {
		observation, err := r.resourceObservation(ctx, b)
		if err != nil {
			if ctx.Err() != nil {
				return r, ctx.Err()
			}
			// Unavailable routes are never known-empty evidence. Defer their
			// restrictive result to relevance, which first checks disjoint
			// scalar dimensions; delivery must not poison unrelated roles.
			continue
		}
		current[b.Policy.ID] = observation
	}
	r.resourcePins = current
	if w == nil {
		return r, nil
	}
	err := w.PolicyControl(ctx, func(m value.Map) error {
		s, err := Load(m)
		if err != nil {
			return err
		}
		if !value.Equal(s.Profile, p) {
			return errors.New("policy resource authority changed")
		}
		if s.ResourceAuthority == nil {
			// Legacy pre-pin admission/clarification can initialize. Established
			// action/native evidence without either pin payload or authority is
			// ambiguous loss, not permission to reconstruct a new identity.
			for _, q := range s.Questions {
				if q.Purpose == "action" {
					if _, exists := s.Resources[q.Policy]; !exists {
						return errors.New("established policy resource evidence missing")
					}
				}
			}
			for _, a := range s.Assessments {
				if _, exists := s.Resources[a.Policy]; !exists {
					return errors.New("established policy resource evidence missing")
				}
			}
		}
		if s.Resources == nil {
			s.Resources = map[string]ResourceObservation{}
		}
		if s.ResourceAuthority == nil {
			s.ResourceAuthority = &ResourceAuthority{Version: 1, Pins: map[string]string{}}
			// Existing legacy payloads establish their own identity. Never
			// replace them with the just-observed current routes.
			for id, observation := range s.Resources {
				s.ResourceAuthority.Pins[id] = value.MustDigest(observation)
			}
		}
		for id, observation := range current {
			if _, exists := s.Resources[id]; !exists {
				s.Resources[id] = observation
				s.ResourceAuthority.Pins[id] = value.MustDigest(observation)
			}
		}
		r.resourcePins = s.Resources
		record := value.Merge(value.Obj(m["go_decision_policies"]), value.Map{})
		record["resources"] = value.Clone(s.Resources)
		record["resource_authority"] = value.Clone(s.ResourceAuthority)
		m["go_decision_policies"] = record
		return nil
	})
	return r, err
}

func (r Resolver) ResourceEvidence(ctx context.Context, b Binding) (value.Map, error) {
	if r.Directory == "" {
		return nil, nil
	}
	observation, err := r.resourceObservation(ctx, b)
	if err != nil {
		return nil, err
	}
	return value.Obj(value.Clone(observation)), nil
}

// Delivered controllers retain their own admitted pins as well. Loss of the
// entire new authority extension cannot turn an already delivered capability
// into a legacy initialization or permit use of a missing payload.
func (r Resolver) retainedResourcePins(s *State) error {
	for id, expected := range r.resourcePins {
		actual, exists := s.Resources[id]
		if !exists || !value.Equal(actual, expected) {
			return errors.New("delivered policy resource evidence missing or changed")
		}
	}
	return nil
}

func (r Resolver) resourceCallContext() context.Context {
	if r.resourceContext != nil {
		return r.resourceContext
	}
	return context.Background()
}
