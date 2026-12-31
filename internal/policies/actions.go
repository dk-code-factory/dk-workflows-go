package policies

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Change describes an exact effect, including both rename endpoints. Hashes are
// content identities, not worker assertions about safety or correctness.
type Change struct {
	Path         string   `json:"path"`
	Aliases      []string `json:"aliases,omitempty"`
	PreviousPath string   `json:"previous_path,omitempty"`
	Kind         string   `json:"kind"`
	Before       string   `json:"before,omitempty"`
	After        string   `json:"after,omitempty"`
	BeforeMode   uint32   `json:"before_mode,omitempty"`
	AfterMode    uint32   `json:"after_mode,omitempty"`
}

// Endpoints keeps aliases attached to their own exact effect, including both
// rename ends. Controllers derive aliases from current filesystem routes.
func (c Change) Endpoints() []string {
	paths := append([]string{c.Path}, c.Aliases...)
	if c.PreviousPath != "" {
		paths = append(paths, c.PreviousPath)
	}
	return canonicalStrings(paths)
}

// Kinds derives structural changes from exact facts as well as the declared
// operation, so a mode/rename label cannot conceal modified content.
func (c Change) Kinds() []string {
	kinds := []string{c.Kind}
	if c.Before != "" && c.After != "" && c.Before != c.After {
		kinds = append(kinds, "modify")
	}
	if c.BeforeMode != c.AfterMode && c.BeforeMode != 0 && c.AfterMode != 0 {
		kinds = append(kinds, "mode")
	}
	return canonicalStrings(kinds)
}

type Action struct {
	Steps    [][]Change `json:"steps,omitempty"` // controller-owned intermediate index/commit effects
	Paths    []string   `json:"paths,omitempty"` // current targets for non-source publications
	Boundary string     `json:"boundary"`
	Changes  []Change   `json:"changes"` // nil is unknown, empty is known no source effects
	Evidence string     `json:"evidence"`
}

// Effects keeps intermediate content identities separate from current physical
// source observations while matching every path/kind in the complete operation.
func (a Action) Effects() []Change {
	if a.Changes == nil || len(a.Steps) == 0 {
		return a.Changes
	}
	out := append([]Change{}, a.Changes...)
	for _, step := range a.Steps {
		out = append(out, step...)
	}
	return out
}

func (a Action) Validate() error {
	if len(a.Steps) > 128 {
		return errors.New("action exceeds bounded intermediate steps")
	}
	total := len(a.Changes)
	for _, step := range a.Steps {
		total += len(step)
		if total > 256 {
			return errors.New("intermediate action requires bounded subdivision")
		}
		if step == nil {
			return errors.New("unknown intermediate change set")
		}
		if e := (Action{Boundary: a.Boundary, Changes: step, Evidence: a.Evidence}).Validate(); e != nil {
			return e
		}
	}

	switch a.Boundary {
	case "apply", "stage", "commit", "push", "ready", "publication":
	default:
		return errors.New("unknown decision action boundary")
	}
	if !digest.MatchString(a.Evidence) {
		return errors.New("missing consumed action evidence")
	}
	if len(a.Changes) > 256 {
		return errors.New("action exceeds bounded change scope")
	}
	seen := map[string]bool{}
	for _, p := range a.Paths {
		if err := preferences.RelativePath(p, false); err != nil {
			return err
		}
	}
	for _, c := range a.Changes {
		if seen[c.Path] {
			return errors.New("duplicate action endpoint")
		}
		seen[c.Path] = true
		if c.BeforeMode&^0777 != 0 || c.AfterMode&^0777 != 0 {
			return errors.New("unsupported source mode")
		}
		if err := preferences.RelativePath(c.Path, false); err != nil {
			return err
		}
		if c.PreviousPath != "" {
			if err := preferences.RelativePath(c.PreviousPath, false); err != nil {
				return err
			}
		}
		if len(c.Aliases) > 2 {
			return errors.New("too many source effect aliases")
		}
		for _, alias := range c.Aliases {
			if err := preferences.RelativePath(alias, false); err != nil {
				return err
			}
		}
		switch c.Kind {
		case "add", "modify", "delete", "rename", "mode":
		default:
			return errors.New("unknown deterministic change kind")
		}
		if c.Kind == "rename" && (c.PreviousPath == "" || c.PreviousPath == c.Path) {
			return errors.New("rename requires both paths")
		}
		switch c.Kind {
		case "add":
			if c.Before != "" || c.BeforeMode != 0 || c.After == "" || c.AfterMode == 0 {
				return errors.New("incomplete add effect")
			}
		case "delete":
			if c.Before == "" || c.BeforeMode == 0 || c.After != "" || c.AfterMode != 0 {
				return errors.New("incomplete delete effect")
			}
		default:
			if c.Before == "" || c.After == "" || c.BeforeMode == 0 || c.AfterMode == 0 {
				return errors.New("incomplete current change effect")
			}
		}
		if c.Before != "" && !digest.MatchString(c.Before) || c.After != "" && !digest.MatchString(c.After) {
			return errors.New("invalid change content identity")
		}
	}
	return nil
}

// Assessment is produced by an explicitly assigned independent semantic task.
// Assignment and Reference identify a separate native semantic task and its
// immutable SDK receipt, never an editing worker assertion.
// It establishes applicability only and cannot authorize a matching human gate.
type Assessment struct {
	Policy        string    `json:"policy"`
	Governing     string    `json:"governing"`
	Scope         string    `json:"scope"`
	Task          string    `json:"task"`
	Assignment    string    `json:"assignment"`
	Reference     value.Map `json:"reference"`
	Applicability string    `json:"applicability"`
	Reason        string    `json:"reason"`
}

func (a Assessment) validate() error {
	if !identifier.MatchString(a.Policy) || !digest.MatchString(a.Governing) || !digest.MatchString(a.Scope) || a.Task == "" || (a.Assignment == "" || a.Assignment == a.Task || a.Reference == nil) || strings.TrimSpace(a.Reason) == "" || len(a.Reason) > 4096 {
		return errors.New("unattributable semantic action assessment")
	}
	id := value.String(a.Reference["task_id"])
	if len(a.Reference) != 5 || id == "" || a.Reference["file"] != id+".json" || a.Reference["assignment"] != a.Assignment || !digest.MatchString(value.String(a.Reference["hash"])) || !digest.MatchString(value.String(a.Reference["original_sha256"])) {
		return errors.New("damaged independent assessment receipt reference")
	}
	switch a.Applicability {
	case "applicable", "not_applicable", "unknown":
		return nil
	}
	return errors.New("unresolved semantic action assessment")
}
func actionContext(c Context, a Action) Context {
	c.Effects = a.Effects()
	c.Boundary = a.Boundary
	c.Evidence = value.MustDigest(value.Map{"consumed": c.Evidence, "action": a})
	c.Paths = a.Paths
	c.ChangeKinds = nil
	if a.Changes != nil {
		c.Paths = []string{}
		c.ChangeKinds = []string{}
	} else if a.Paths != nil && len(a.Steps) > 0 {
		// Partial steps add known endpoints but cannot establish a complete plan.
		c.Paths = append([]string{}, a.Paths...)
		for _, step := range a.Steps {
			for _, change := range step {
				c.Paths = append(c.Paths, change.Endpoints()...)
			}
		}
	}
	for _, change := range c.Effects {
		c.Paths = append(c.Paths, change.Endpoints()...)
		c.ChangeKinds = append(c.ChangeKinds, change.Kinds()...)
	}
	c.Paths = canonicalStrings(c.Paths)
	c.ChangeKinds = canonicalStrings(c.ChangeKinds)
	// Exception and behavioral classifications always require explicit semantic
	// evidence; an empty worker-supplied list cannot exclude a repository decision.
	c.DecisionExceptions = nil
	return c
}
func SemanticAssessmentRequired(p Policy) bool { return semanticPolicy(p) }

func semanticPolicy(p Policy) bool {
	if p.Scope.Semantic != "" || len(p.Scope.DecisionExceptions) > 0 {
		return true
	}
	for _, k := range p.Scope.ChangeKinds {
		switch k {
		case "add", "modify", "delete", "rename", "mode":
		default:
			return true
		}
	}
	return false
}
func actionRelevant(r Resolver, b Binding, c Context) (bool, error) {
	copy := b
	if semanticPolicy(copy.Policy) {
		copy.Policy.Scope.DecisionExceptions = nil
		// Semantic conditions do not erase known structural exclusions. Kinds
		// are OR alternatives, so any unclassified semantic alternative keeps
		// applicability unresolved even when the structural alternatives miss.
		for _, kind := range copy.Policy.Scope.ChangeKinds {
			switch kind {
			case "add", "modify", "delete", "rename", "mode":
			default:
				copy.Policy.Scope.ChangeKinds = nil
			}
		}
	}
	if c.Effects == nil {
		copy.Policy.Scope.ChangeKinds = nil
		return r.Relevant(copy, c)
	}
	// Preserve path/kind association, including both rename endpoints.
	for _, change := range c.Effects {
		one := c
		one.Paths = change.Endpoints()
		one.ChangeKinds = change.Kinds()
		relevant, err := r.Relevant(copy, one)
		if err != nil || relevant {
			return relevant, err
		}
	}
	return b.Policy.StopWorkflow, nil
}
func actionNeedsSemantic(r Resolver, b Binding, c Context) (bool, error) {
	p := b.Policy
	if p.Scope.Semantic != "" || len(p.Scope.DecisionExceptions) > 0 {
		return true, nil
	}
	if !semanticPolicy(p) {
		return false, nil
	}
	// Deterministic matches remain binding even alongside semantic alternatives.
	for _, change := range c.Effects {
		one := c
		one.Paths = change.Endpoints()
		one.ChangeKinds = change.Kinds()
		matched, err := r.Relevant(b, one)
		if err != nil || matched {
			return false, err
		}
	}
	return true, nil
}
func scopedActionContext(p Policy, c Context) Context {
	c.Task = strings.Join(p.Scope.Tasks, ",")
	c.Root = ""
	c.Origins = nil
	c.Mode = strings.Join(p.Scope.Modes, ",")
	return c
}

func assessmentKey(policy string, c Context) string {
	return value.MustDigest(value.Map{"policy": policy, "scope": value.MustDigest(c)})
}

// RecordAssessment is a controller entry, not a public answer/worker-input API.
// The caller derives current action bytes/routes and supplies a separate engine
// assignment with its immutable SDK receipt. CheckAction rechecks that proof.
func RecordAssessment(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action, policy, assignment string, reference value.Map, applicability, reason string) error {
	r.resourceContext = ctx
	if w == nil {
		return errors.New("semantic assessment requires retained workflow control")
	}
	if err := a.Validate(); err != nil {
		return err
	}
	c = actionContext(c, a)
	return w.PolicyControl(ctx, func(m value.Map) error {
		s, err := Load(m)
		if err != nil {
			return err
		}
		if !value.Equal(s.Profile, p) {
			return errors.New("changed action policy authority")
		}
		if err = r.retainedResourcePins(s); err != nil {
			return err
		}
		for _, b := range p.Bindings {
			if b.Policy.ID != policy {
				continue
			}
			if !semanticPolicy(b.Policy) {
				return errors.New("deterministic path/change rules cannot be waived by semantic assessment")
			}
			if err = r.Current(p.Request, b); err != nil {
				return err
			}
			relevant, err := actionRelevant(r, b, c)
			if err != nil {
				return err
			}
			if !relevant {
				return errors.New("assessment outside selected scope")
			}
			scope, err := r.retainedActionScope(s, b, c)
			if err != nil {
				return err
			}
			assessment := Assessment{Policy: policy, Governing: governing(b), Scope: value.MustDigest(scope), Task: c.Task, Assignment: assignment, Reference: reference, Applicability: applicability, Reason: reason}
			if err = validateAssessmentProof(ctx, r, assessment); err != nil {
				return err
			}
			if s.Assessments == nil {
				s.Assessments = map[string]Assessment{}
			}
			key := assessmentKey(policy, scope)
			if prior, ok := s.Assessments[key]; ok && !value.Equal(prior, assessment) {
				return errors.New("semantic assessment already retained; changed meaning requires fresh evidence")
			}
			s.Assessments[key] = assessment
			saveState(m, s)
			return nil
		}
		return errors.New("unknown action policy")
	})
}

// CheckAction is the binding consumption boundary for actual edits and current
// publication, and the stage/commit/push/readiness contract for later controllers.
// It retains scoped questions without reserving attempts or changing siblings.
func CheckAction(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action) error {
	if err := servicepolicy.Local(ctx, a.Boundary); err != nil {
		return err
	}
	r.resourceContext = ctx
	if p == nil {
		return nil
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if err := a.Validate(); err != nil {
		return err
	}
	if p.Repository != r.Identity() {
		return errors.New("action policy repository changed")
	}
	c = actionContext(c, a)
	var blocked []string
	check := func(s *State) error {
		if !value.Equal(s.Profile, p) {
			return errors.New("changed action policy authority")
		}
		if w != nil {
			if err := r.retainedResourcePins(s); err != nil {
				return err
			}
			// Include routes that first became observable after tool delivery.
			r.resourcePins = s.Resources
		}
		for _, b := range p.Bindings {
			relevant, err := actionRelevant(r, b, c)
			if err != nil {
				return err
			}
			if !relevant {
				continue
			}
			if err = r.Current(p.Request, b); err != nil {
				return err
			}
			if b.Policy.StopWorkflow {
				blocked = append(blocked, "explicit whole-workflow stop: "+b.Policy.ID)
				continue
			}
			scope, err := r.retainedActionScope(s, b, c)
			if err != nil {
				return err
			}
			unknownSource := a.Boundary == "apply" && a.Changes == nil
			needsSemantic := false
			if !unknownSource {
				needsSemantic, err = actionNeedsSemantic(r, b, c)
				if err != nil {
					return err
				}
			}
			if needsSemantic {
				assessment, ok := s.Assessments[assessmentKey(b.Policy.ID, scope)]
				if !ok || assessment.Governing != governing(b) || assessment.Scope != value.MustDigest(scope) || validateAssessmentProof(ctx, r, assessment) != nil || assessment.Applicability == "unknown" {
					blocked = append(blocked, "binding human gate "+b.Policy.ID+": attributable current semantic assessment required")
					continue
				}
				if assessment.Applicability == "not_applicable" {
					continue
				}
			}
			id := questionID(b.Policy.ID, governing(b), scope)
			q, ok := s.Questions[id]
			if !ok {
				if w != nil {
					if err := r.pinQuestionResources(s, b, c, scope); err != nil {
						return err
					}
				}
				q = Question{ID: id, Policy: b.Policy.ID, Governing: governing(b), Scope: scope, Text: b.Policy.Instruction, Purpose: "action"}
				s.Questions[id] = q
			}
			if unknownSource {
				blocked = append(blocked, "binding human gate "+b.Policy.ID+": exact source-effect plan required; generic permission cannot authorize unknown outputs")
			} else if q.Answer == nil || !q.Answer.Permit {
				blocked = append(blocked, fmt.Sprintf("binding human gate %s: explicit action permission required: %s", b.Policy.ID, id))
			} else if err := validateQuestionOriginal(w, q); err != nil {
				return err
			}
		}
		return nil
	}
	if w == nil {
		if err := check(&State{Profile: p, Questions: map[string]Question{}}); err != nil {
			return err
		}
	} else {
		if err := w.PolicyControl(ctx, func(m value.Map) error {
			s, err := Load(m)
			if err != nil {
				return err
			}
			if err = check(s); err != nil {
				return err
			}
			saveState(m, s)
			return nil
		}); err != nil {
			return err
		}
	}
	if len(blocked) > 0 {
		return errors.New(strings.Join(blocked, "; "))
	}
	return nil
}

// Validate the immutable SDK receipt on every consumption; shape-valid worker
// claims and arbitrary receipt IDs cannot establish independent assessment.
func validateAssessmentProof(ctx context.Context, r Resolver, a Assessment) error {
	if err := a.validate(); err != nil {
		return err
	}
	result, err := tasks.ValidateNativeReceipt(ctx, r.Locations, a.Assignment, a.Reference)
	if err != nil {
		return err
	}
	report, err := value.StructuredReport(value.String(result["text"]))
	if err != nil {
		return err
	}
	if result["agent"] != "reviewer" || report["complete"] != true || report["policy"] != a.Policy || report["scope"] != a.Scope || report["applicability"] != a.Applicability || report["reason"] != a.Reason {
		return errors.New("native assessment does not prove selected action scope and meaning")
	}
	return nil
}
func SelectedAssessment(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action, policy string) (*Assessment, error) {
	r.resourceContext = ctx
	if w == nil {
		return nil, errors.New("semantic assessment requires retained control")
	}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	c = actionContext(c, a)
	state, err := ReadReportState(ctx, w, false)
	if err != nil {
		return nil, err
	}
	if !value.Equal(state.Profile, p) || p.Repository != r.Identity() {
		return nil, errors.New("changed assessment authority")
	}
	if err = r.retainedResourcePins(state); err != nil {
		return nil, err
	}
	found := false
	for _, binding := range p.Bindings {
		if binding.Policy.ID == policy {
			found = true
			if err := r.Current(p.Request, binding); err != nil {
				return nil, err
			}
			if relevant, e := actionRelevant(r, binding, c); e != nil {
				return nil, e
			} else if !relevant {
				return nil, nil
			}
			c, err = r.retainedActionScope(state, binding, c)
			if err != nil {
				return nil, err
			}
		}
	}
	if !found {
		return nil, errors.New("unknown assessment policy")
	}
	if assessment, ok := state.Assessments[assessmentKey(policy, c)]; ok {
		if err := validateAssessmentProof(ctx, r, assessment); err != nil {
			return nil, err
		}
		return &assessment, nil
	}
	return nil, nil
}

// AssessmentScope is supplied only by a controller after deriving the action.
func AssessmentScope(c Context, a Action, p Policy) string {
	return value.MustDigest(scopedActionContext(p, actionContext(c, a)))
}

// RequiredActionPermit consumes a dedicated sourced action permission. Generic
// workflow/commit permission and semantic non-applicability cannot satisfy it.
// The caller must still check all other currently applicable policies.
func RequiredActionPermit(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action, policyID string) (string, error) {
	if p == nil || w == nil {
		return "", errors.New("separate sourced " + policyID + " permission required")
	}
	found := false
	for _, b := range p.Bindings {
		if b.Policy.ID == policyID {
			found = true
		}
	}
	if !found {
		return "", errors.New("separate sourced " + policyID + " permission required")
	}
	if err := CheckAction(ctx, w, p, r, c, a); err != nil {
		return "", err
	}
	r.resourceContext = ctx
	c = actionContext(c, a)
	s, err := ReadReportState(ctx, w, false)
	if err != nil {
		return "", err
	}
	for _, b := range p.Bindings {
		if b.Policy.ID != policyID {
			continue
		}
		relevant, err := actionRelevant(r, b, c)
		if err != nil {
			return "", err
		}
		if !relevant {
			continue
		}
		scope, err := r.retainedActionScope(s, b, c)
		if err != nil {
			return "", err
		}
		q, ok := s.Questions[questionID(b.Policy.ID, governing(b), scope)]
		if !ok || q.Purpose != "action" || q.Answer == nil || !q.Answer.Permit {
			return "", errors.New("exact sourced " + policyID + " action permission required")
		}
		if err = validateQuestionOriginal(w, q); err != nil {
			return "", err
		}
		return q.Answer.Source, nil
	}
	return "", errors.New("dedicated permission does not cover this exact action")
}
