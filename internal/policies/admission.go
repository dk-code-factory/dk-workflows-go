package policies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Resolver struct {
	actionTransition                *ActionTransition
	resourcePins                    map[string]ResourceObservation
	resourceContext                 context.Context
	Locations                       storage.Locations
	Repository, Upstream, Directory string
}

func (r Resolver) Identity() string {
	if r.Repository != "" {
		return r.Repository
	}
	if r.Directory != "" {
		return "path:" + r.Directory
	}
	return ""
}
func (r Resolver) preferences() (preferences.Store, error) {
	id := r.Identity()
	if !strings.HasPrefix(id, "remote:") && !strings.HasPrefix(id, "path:") {
		id = "remote:" + id
	}
	return preferences.New(r.Locations, r.Directory, id)
}

func (r Resolver) preferenceRecord(id string) (value.Map, error) {
	s, err := r.preferences()
	if err != nil {
		return nil, err
	}
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, raw := range value.List(list["records"]) {
		record := value.Obj(raw)
		if record["id"] == id {
			return record, nil
		}
	}
	return nil, errors.New("policy preference source unavailable")
}
func preferenceScope(p Policy, record value.Map) Policy {
	scope := value.Obj(record["scope"])
	selectors := func(raw any) []decisions.Selector {
		out := []decisions.Selector{}
		for _, v := range value.List(raw) {
			m := value.Obj(v)
			out = append(out, decisions.Selector{Kind: value.String(m["type"]), Path: value.String(m["path"])})
		}
		return out
	}
	p.Scope.Paths = selectors(scope["include"])
	p.Scope.Exclusions = selectors(scope["exclude"])
	p.Scope.Modes = []string{}
	for _, raw := range value.List(record["applies_to"]) {
		p.Scope.Modes = append(p.Scope.Modes, value.String(raw))
	}
	if condition := value.String(scope["condition"]); condition != "" {
		if !strings.Contains(p.Scope.Semantic, condition) {
			p.Scope.Semantic = strings.TrimSpace(p.Scope.Semantic + "; " + condition)
		}
		if p.Ambiguity == "" {
			p.Ambiguity = "Clarify applicability of the sourced preference condition: " + condition
		}
	}
	return p
}
func (r Resolver) preservePreferenceScope(p Policy) (Policy, error) {
	if p.Source.Kind != "preference" {
		return p, nil
	}
	rec, err := r.preferenceRecord(p.Source.ID)
	if err != nil {
		return p, err
	}
	derived := preferenceScope(p, rec)
	if len(p.Scope.Tasks) > 0 || len(p.Scope.ChangeKinds) > 0 || len(p.Scope.DecisionExceptions) > 0 || len(p.Scope.Paths) > 0 && !value.Equal(p.Scope.Paths, derived.Scope.Paths) || len(p.Scope.Exclusions) > 0 && !value.Equal(p.Scope.Exclusions, derived.Scope.Exclusions) || len(p.Scope.Modes) > 0 && !value.Equal(p.Scope.Modes, derived.Scope.Modes) {
		return p, errors.New("interpretation cannot narrow or replace the source preference's applicability")
	}
	return derived, nil
}

// Relevant uses the union of admitted and current source scope. A changed source
// may broaden applicability, but cannot silently remove an accepted user gate.
func (r Resolver) Relevant(b Binding, c Context) (bool, error) {
	if r.Directory != "" {
		return r.resourceRelevant(b, c)
	}
	if Matches(b.Policy, c) {
		return true, nil
	}
	if b.Policy.Source.Kind != "preference" {
		return false, nil
	}
	rec, err := r.preferenceRecord(b.Policy.Source.ID)
	if err != nil {
		return false, nil
	} // retained scope remains binding; unrelated work has not consumed this source
	return Matches(preferenceScope(b.Policy, rec), c), nil
}

// decisionStore uses only controller-resolved scope and effective configuration;
// policy interpretation never supplies an authority override or discovers remotes.
func (r Resolver) decisionStore() (*decisions.Store, error) {
	s, err := decisions.New(r.Locations, r.Repository, r.Directory)
	if err != nil {
		return nil, err
	}
	settings, err := (config.Loader{Locations: r.Locations}).Effective(config.RepoDecisions, s.Repository, r.Upstream, nil)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(settings.Options["authority"])
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &s.Policy); err != nil {
		return nil, err
	}
	return s, nil
}

func (r Resolver) source(p Policy, request string) (string, string, error) {
	var projection any
	var text, authority string
	switch p.Source.Kind {
	case "request":
		text = request
		authority = "user"
		projection = value.Map{"request": value.Hash([]byte(request))}
	case "preference":
		s, err := r.preferences()
		if err != nil {
			return "", "", err
		}
		list, err := s.List()
		if err != nil {
			return "", "", err
		}
		for _, raw := range value.List(list["records"]) {
			rec := value.Obj(raw)
			if rec["id"] == p.Source.ID {
				projection = rec
				text = value.String(rec["prompt"])
				authority = "preference:" + value.String(value.Obj(rec["owner"])["type"])
				break
			}
		}
	case "decision":
		s, err := r.decisionStore()
		if err != nil {
			return "", "", err
		}
		d, proofs, err := s.PolicyEvidence(p.Source.ID)
		if err != nil {
			return "", "", err
		}
		authority = "repository-decision"
		for _, raw := range proofs {
			if value.Obj(raw)["kind"] == "user" {
				authority = "user"
			}
		}

		projection = value.Map{"decision": decisions.AssessmentSubject(d), "status": d.Status, "proofs": proofs, "authority_policy": value.Map{"repository": s.Repository, "upstream": r.Upstream, "policy": s.Policy}}
		text = d.Constraint
	}
	if projection == nil || !strings.Contains(text, p.Source.Quote) {
		return "", "", errors.New("policy quote must identify available original governing evidence")
	}
	return value.MustDigest(projection), authority, nil
}
func (r Resolver) Admit(request string, a Admission) (*Profile, error) {
	if len(a.Policies) > 128 {
		return nil, errors.New("at most 128 scoped policies per admission")
	}
	p := &Profile{Version: 1, Repository: r.Identity(), Request: value.Hash([]byte(request)), Bindings: []Binding{}}
	for _, policy := range a.Policies {
		var err error
		policy, err = r.preservePreferenceScope(policy)
		if err != nil {
			return nil, err
		}
		if err := policy.Validate(); err != nil {
			return nil, err
		}
		governing, authority, err := r.source(policy, request)
		if err != nil {
			return nil, fmt.Errorf("policy %s: %w", policy.ID, err)
		}
		governing, err = r.exceptions(policy, governing)
		if err != nil {
			return nil, err
		}

		p.Bindings = append(p.Bindings, Binding{Policy: policy, Authority: authority, Governing: governing})
	}
	return p, p.Validate()
}

func (r Resolver) exceptions(p Policy, governing string) (string, error) {
	if len(p.Scope.DecisionExceptions) == 0 {
		return governing, nil
	}
	s, err := r.decisionStore()
	if err != nil {
		return "", err
	}
	refs := value.Map{}
	for _, id := range p.Scope.DecisionExceptions {
		d, proofs, err := s.PolicyEvidence(id)
		if err != nil {
			return "", err
		}
		refs[id] = value.Map{"decision": decisions.AssessmentSubject(d), "proofs": proofs, "authority_policy": value.Map{"repository": s.Repository, "upstream": r.Upstream, "policy": s.Policy}}
	}
	return value.MustDigest(value.Map{"source": governing, "exceptions": refs}), nil
}

// Current follows compact original-request evidence, without copying its text
// into children or every retained task capture. Quotes were verified at admission.
func (r Resolver) Current(requestHash string, b Binding) error {
	var governing, authority string
	var err error
	if b.Policy.Source.Kind == "request" {
		if !digest.MatchString(requestHash) {
			return errors.New("missing original request evidence")
		}
		governing = value.MustDigest(value.Map{"request": requestHash})
		authority = "user"
	} else {
		governing, authority, err = r.source(b.Policy, "")
		if err != nil {
			return err
		}
	}
	governing, err = r.exceptions(b.Policy, governing)
	if err != nil {
		return err
	}
	if governing != b.Governing || authority != b.Authority {
		return errors.New("decision-policy governing source changed; retained gate needs reassessment")
	}
	return nil
}

// AssessmentEvidence supplies the actual verified commitments referenced by an
// exception rule. IDs and valid proof hashes alone do not explain its meaning.
func (r Resolver) AssessmentEvidence(request string, b Binding) (value.Map, error) {
	if err := r.Current(request, b); err != nil {
		return nil, err
	}
	evidence := value.Map{"binding": b}
	ids := append([]string{}, b.Policy.Scope.DecisionExceptions...)
	if b.Policy.Source.Kind == "decision" {
		ids = append(ids, b.Policy.Source.ID)
	}
	if len(ids) > 0 {
		store, err := r.decisionStore()
		if err != nil {
			return nil, err
		}
		decisions := value.Map{}
		for _, id := range ids {
			d, proofs, err := store.PolicyEvidence(id)
			if err != nil {
				return nil, err
			}
			decisions[id] = value.Map{"constraint": d.Constraint, "scope": d.Scope, "rationale": d.Rationale, "proofs": proofs}
		}
		evidence["decisions"] = decisions
	}
	encoded, err := value.Canonical(evidence)
	if err != nil {
		return nil, err
	}
	if len(encoded) > 16<<10 {
		return nil, errors.New("governing semantic evidence exceeds bounded assignment; subdivide policy scope")
	}
	return evidence, nil
}
