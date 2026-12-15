package policies

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Context struct {
	ObservedSources    *SourceObservations `json:"observed_sources,omitempty"`
	Effects            []Change            `json:"effects,omitempty"`
	Boundary           string              `json:"boundary,omitempty"`
	Root               string              `json:"root,omitempty"`
	Origins            []string            `json:"origins,omitempty"`
	Mode               string              `json:"mode,omitempty"`
	Evidence           string              `json:"evidence,omitempty"`
	Task               string              `json:"task"`
	Paths              []string            `json:"paths"` // nil means unknown, empty means no source paths
	ChangeKinds        []string            `json:"change_kinds"`
	DecisionExceptions []string            `json:"decision_exceptions"`
}
type Question struct {
	AnswerOriginal string  `json:"answer_original,omitempty"`
	Purpose        string  `json:"purpose,omitempty"`
	ID             string  `json:"id"`
	Policy         string  `json:"policy"`
	Governing      string  `json:"governing"`
	Scope          Context `json:"scope"`
	Text           string  `json:"text"`
	Answer         *Answer `json:"answer,omitempty"`
}

// Clarification is a compact controller projection for one currently applicable
// answer. Original statement/history remain in the retained control record.
type Clarification struct {
	Policy         string `json:"policy"`
	Question       string `json:"question"`
	Governing      string `json:"governing"`
	Scope          string `json:"scope"`
	Source         string `json:"source"`
	Interpretation string `json:"interpretation"`
}

type Answer struct {
	Permit         bool   `json:"permit,omitempty"`
	Source         string `json:"source,omitempty"`
	Question       string `json:"question"`
	Governing      string `json:"governing"`
	Statement      string `json:"statement"`
	Interpretation string `json:"interpretation"`
}
type State struct {
	Version           int                            `json:"version,omitempty"`
	QuestionHistory   *QuestionHistory               `json:"question_history,omitempty"`
	QuestionAuthority map[string]string              `json:"question_authority"`
	ResourceAuthority *ResourceAuthority             `json:"resource_authority,omitempty"`
	Resources         map[string]ResourceObservation `json:"resources,omitempty"`
	Assessments       map[string]Assessment          `json:"assessments,omitempty"`
	Profile           *Profile                       `json:"profile"`
	Questions         map[string]Question            `json:"questions"`
}

func (s *State) validate() error {
	if err := s.Profile.Validate(); err != nil {
		return err
	}
	if s.Questions == nil {
		return errors.New("missing retained policy questions")
	}
	if s.Version != 0 && s.Version != 1 || s.Version == 0 && s.QuestionAuthority != nil {
		return errors.New("unsupported policy decision history")
	}
	if s.Version == 0 && s.QuestionHistory != nil {
		return errors.New("legacy history cannot acquire a replacement seal")
	}
	if s.Version == 1 {
		if s.QuestionAuthority == nil || len(s.QuestionAuthority) != len(s.Questions) {
			return errors.New("missing policy decision history")
		}
		for id, q := range s.Questions {
			if s.QuestionAuthority[id] != value.MustDigest(q) {
				return errors.New("changed or partial policy decision history")
			}
		}
		if s.QuestionHistory == nil || s.QuestionHistory.Version != 1 || s.QuestionHistory.Count != len(s.Questions) || s.QuestionHistory.Digest != value.MustDigest(s.QuestionAuthority) {
			return errors.New("missing, partial or unsupported policy question history seal")
		}
	}
	if a := s.ResourceAuthority; a != nil {
		if a.Version != 1 || a.Pins == nil || len(a.Pins) != len(s.Resources) {
			return errors.New("missing or damaged established policy resources")
		}
		for id, hash := range a.Pins {
			observation, exists := s.Resources[id]
			if !exists || !digest.MatchString(hash) || value.MustDigest(observation) != hash {
				return errors.New("established policy resource identity missing or changed")
			}
		}
	}
	for id, observation := range s.Resources {
		found := false
		for _, b := range s.Profile.Bindings {
			found = found || b.Policy.ID == id
		}
		if !found {
			return errors.New("policy resource observation lost governing policy")
		}
		if err := observation.validate(); err != nil {
			return err
		}
	}
	for key, a := range s.Assessments {
		if err := a.validate(); err != nil {
			return err
		}
		if key != value.MustDigest(value.Map{"policy": a.Policy, "scope": a.Scope}) {
			return errors.New("damaged action assessment key")
		}
		found := false
		for _, b := range s.Profile.Bindings {
			found = found || b.Policy.ID == a.Policy && governing(b) == a.Governing
		}
		if !found {
			return errors.New("assessment lost governing policy")
		}
	}
	for id, q := range s.Questions {
		if err := validateSourceObservations(q.Scope.ObservedSources); err != nil {
			return err
		}
		if id != q.ID || !digest.MatchString(q.Governing) || q.Text == "" || q.ID != questionID(q.Policy, q.Governing, q.Scope) {
			return errors.New("damaged scoped policy question")
		}
		found := false
		for _, b := range s.Profile.Bindings {
			found = found || b.Policy.ID == q.Policy && governing(b) == q.Governing && (q.Purpose == "" && b.Policy.Ambiguity == q.Text || q.Purpose == "action" && b.Policy.Instruction == q.Text && q.Scope.Boundary != "")
		}
		if !found {
			return errors.New("question lost governing policy")
		}
		if q.Purpose != "" && q.Purpose != "action" {
			return errors.New("unknown decision question purpose")
		}
		if q.Answer != nil {
			if err := validateAnswer(q, *q.Answer); err != nil {
				return err
			}
			if s.Version == 1 && !digest.MatchString(q.AnswerOriginal) {
				return errors.New("missing original policy answer reference")
			}
		} else if q.AnswerOriginal != "" {
			return errors.New("original policy answer lost its accepted answer")
		}
	}
	return nil
}
func Load(m value.Map) (*State, error) {
	raw, ok := m["go_decision_policies"]
	if !ok {
		return nil, errors.New("missing retained decision policies")
	}
	var state State
	if record := value.Obj(raw); record != nil {
		if history, exists := record["question_history"]; exists {
			h := value.Obj(history)
			if len(h) != 3 || h["version"] == nil || h["count"] == nil || h["digest"] == nil {
				return nil, errors.New("partial or unsupported policy question history seal")
			}
		}
		if authority, exists := record["resource_authority"]; exists {
			a := value.Obj(authority)
			if a == nil || value.Obj(a["pins"]) == nil {
				return nil, errors.New("damaged retained resource authority")
			}
			for key := range a {
				if key != "version" && key != "pins" {
					return nil, errors.New("unsupported retained resource authority field")
				}
			}
		}
		if v, present := record["resources"]; present && value.Obj(v) == nil {
			return nil, errors.New("damaged retained policy resources")
		}
		for _, entry := range value.Obj(record["resources"]) {
			for key := range value.Obj(entry) {
				if key != "version" && key != "scopes" && key != "routes" {
					return nil, errors.New("unsupported retained policy resource field")
				}
			}
			for _, scope := range value.List(value.Obj(entry)["scopes"]) {
				for key := range value.Obj(scope) {
					if key != "paths" && key != "exclusions" && key != "modes" {
						return nil, errors.New("unsupported retained resource scope field")
					}
				}
				for _, field := range []string{"paths", "exclusions"} {
					for _, selector := range value.List(value.Obj(scope)[field]) {
						for key := range value.Obj(selector) {
							if key != "kind" && key != "path" {
								return nil, errors.New("unsupported retained resource selector field")
							}
						}
					}
				}
			}
		}
		if v, present := record["assessments"]; present && value.Obj(v) == nil {
			return nil, errors.New("damaged retained assessments")
		}
	}
	if err := Decode(raw, &state); err != nil {
		return nil, err
	}
	return &state, state.validate()
}
func Bind(ctx context.Context, w *tasks.Workflow, p *Profile) error {
	if err := p.Validate(); err != nil {
		return err
	}
	return w.PolicyControl(ctx, func(m value.Map) error {
		if _, exists := m["go_decision_policies"]; exists {
			s, err := Load(m)
			if err != nil {
				return err
			}
			if !value.Equal(s.Profile, p) {
				return errors.New("accepted decision policies cannot be replaced")
			}
			return nil
		}
		saveState(m, &State{Version: 1, Profile: p, Questions: map[string]Question{}})
		return nil
	})
}
func Read(ctx context.Context, w *tasks.Workflow) (*State, error) {
	return read(ctx, w, false)
}

// TryRead preserves the same retained-state validation without waiting for an
// unavailable control lock, for an immediate status observation.
func TryRead(ctx context.Context, w *tasks.Workflow) (*State, error) {
	return read(ctx, w, true)
}
func read(ctx context.Context, w *tasks.Workflow, immediate bool) (*State, error) {
	inspect := w.InspectPolicies
	if immediate {
		inspect = w.TryInspectPolicies
	}
	var s *State
	err := inspect(ctx, func(m value.Map) error { var err error; s, err = loadRetained(w, m); return err })
	return s, err
}
func governing(b Binding) string { return value.MustDigest(b) }
func questionID(policy, governing string, c Context) string {
	return "policy-" + value.MustDigest(value.Map{"policy": policy, "governing": governing, "scope": c})[:32]
}
func anyOverlap(a, b []string) bool {
	if a == nil || b == nil {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
func Matches(p Policy, c Context) bool {
	// Preference records do not define these dimensions. New admission rejects
	// them; old retained bindings keep their bytes/proofs but cannot use caller-
	// added kinds or exceptions to narrow the original preference's scope.
	if p.Source.Kind == "preference" {
		p.Scope.ChangeKinds = nil
		p.Scope.DecisionExceptions = nil
	}
	if p.StopWorkflow {
		return true
	}
	if len(p.Scope.Tasks) > 0 {
		match := false
		root := c.Root
		if root == "" {
			root, _, _ = strings.Cut(c.Task, "/")
		}
		origins := append(append([]string{}, c.Origins...), c.Task)
		for _, selector := range p.Scope.Tasks {
			target := selector
			if selector == "." {
				match = true
				break
			}
			if selector != root && !strings.HasPrefix(selector, root+"/") {
				target = root + "/" + selector
			}
			for _, origin := range origins {
				match = match || origin == target || strings.HasPrefix(origin, target+"/")
			}
		}
		if !match {
			return false
		}
	}
	if len(p.Scope.Modes) > 0 && c.Mode != "" && !anyOverlap(p.Scope.Modes, []string{c.Mode}) {
		return false
	}
	if (len(p.Scope.Paths) > 0 || len(p.Scope.Exclusions) > 0) && c.Paths != nil {
		match := false
		for _, path := range c.Paths {
			included := len(p.Scope.Paths) == 0
			for _, sel := range p.Scope.Paths {
				included = included || preferences.Matches(value.Map{"type": sel.Kind, "path": sel.Path}, path)
			}
			for _, sel := range p.Scope.Exclusions {
				if preferences.Matches(value.Map{"type": sel.Kind, "path": sel.Path}, path) {
					included = false
					break
				}
			}
			match = match || included
		}
		if !match {
			return false
		}
	}
	if len(p.Scope.ChangeKinds) > 0 && !anyOverlap(p.Scope.ChangeKinds, c.ChangeKinds) {
		return false
	}
	return len(p.Scope.DecisionExceptions) == 0 || anyOverlap(p.Scope.DecisionExceptions, c.DecisionExceptions)
}

// Evaluate admits interpretation only. A clear or clarified gate stays in the
// profile and cannot authorize any action. No attempt or retry is reserved here.
func Evaluate(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context) ([]Binding, error) {
	return evaluate(ctx, w, p, r, c, true, nil)
}

// CheckAdmission checks retained authority, current applicable sources and stops
// before preparation. Clarifications require the selected prepared evidence and
// are created only by Evaluate, before semantic/native admission.
func CheckAdmission(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context) error {
	_, err := evaluate(ctx, w, p, r, c, false, nil)
	return err
}

// ResolveClarifications selects meaning only after exact scope/source/answer
// validation. It never grants an action permission or delivers other history.
func ResolveClarifications(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context) ([]Clarification, error) {
	selected := []Clarification{}
	_, err := evaluate(ctx, w, p, r, c, true, &selected)
	if err != nil {
		return nil, err
	}
	return selected, nil
}
func evaluate(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, clarify bool, selected *[]Clarification) ([]Binding, error) {
	r.resourceContext = ctx
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if p.Repository != r.Identity() {
		return nil, errors.New("decision-policy request/context changed")
	}
	c.Paths = canonicalStrings(c.Paths)
	c.ChangeKinds = canonicalStrings(c.ChangeKinds)
	c.DecisionExceptions = canonicalStrings(c.DecisionExceptions)
	applicable := []Binding{}
	var blocked []string
	evaluate := func(s *State) error {
		if !value.Equal(s.Profile, p) {
			return errors.New("decision-policy admission differs from retained original")
		}
		if w != nil {
			if err := r.retainedResourcePins(s); err != nil {
				return err
			}
		}
		for _, b := range p.Bindings {
			relevant, err := r.Relevant(b, c)
			if err != nil {
				return err
			}
			if !relevant {
				continue
			}
			applicable = append(applicable, b)
			if err := r.Current(p.Request, b); err != nil {
				blocked = append(blocked, fmt.Sprintf("policy %s needs-refresh: %v", b.Policy.ID, err))
				continue
			}
			if b.Policy.StopWorkflow {
				blocked = append(blocked, "explicit whole-workflow stop: "+b.Policy.ID)
				continue
			}
			if !clarify || b.Policy.Ambiguity == "" {
				continue
			}
			scope := c
			scope.Task = strings.Join(b.Policy.Scope.Tasks, ",")
			scope.Root = ""
			scope.Origins = nil
			scope.Mode = strings.Join(b.Policy.Scope.Modes, ",")
			id := questionID(b.Policy.ID, governing(b), scope)
			q, ok := s.Questions[id]
			if !ok {
				q = Question{ID: id, Policy: b.Policy.ID, Governing: governing(b), Scope: scope, Text: b.Policy.Ambiguity}
				s.Questions[id] = q
			}
			if q.Answer == nil {
				blocked = append(blocked, "scoped policy clarification required: "+id)
			} else {
				if err := validateQuestionOriginal(w, q); err != nil {
					return err
				}
				if selected != nil {
					*selected = append(*selected, Clarification{Policy: q.Policy, Question: q.ID, Governing: q.Governing, Scope: value.MustDigest(q.Scope), Source: q.Answer.Source, Interpretation: q.Answer.Interpretation})
				}
			}
		}
		return nil
	}
	if w == nil {
		s := &State{Profile: p, Questions: map[string]Question{}}
		if err := evaluate(s); err != nil {
			return nil, err
		}
	} else if !clarify {
		if err := w.InspectPolicies(ctx, func(m value.Map) error {
			s, err := Load(m)
			if err != nil {
				return err
			}
			return evaluate(s)
		}); err != nil {
			return nil, err
		}
	} else {
		err := w.PolicyControl(ctx, func(m value.Map) error {
			s, err := Load(m)
			if err != nil {
				return err
			}
			if err = evaluate(s); err != nil {
				return err
			}
			saveState(m, s)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(blocked) > 0 {
		return applicable, errors.New(strings.Join(blocked, "; "))
	}
	return applicable, nil
}
func validateAnswer(q Question, a Answer) error {
	if a.Permit && q.Purpose != "action" {
		return errors.New("clarification cannot grant action permission")
	}
	if len(a.Statement) > 4096 || !utf8.ValidString(a.Statement) || !utf8.ValidString(a.Interpretation) || a.Source != value.Hash([]byte(a.Statement)) || a.Question != q.ID || a.Governing != q.Governing || strings.TrimSpace(a.Statement) == "" || strings.TrimSpace(a.Interpretation) == "" || !strings.Contains(a.Statement, a.Interpretation) {
		return errors.New("explicit sourced clarification must match the exact question and governing scope")
	}
	return nil
}
func AnswerQuestion(ctx context.Context, w *tasks.Workflow, r Resolver, a Answer) error {
	if a.Source == "" {
		a.Source = value.Hash([]byte(a.Statement))
	}
	return w.PolicyControl(ctx, func(m value.Map) error {
		s, err := Load(m)
		if err != nil {
			return err
		}
		q, ok := s.Questions[a.Question]
		if !ok {
			return errors.New("unknown scoped clarification")
		}
		if err = validateAnswer(q, a); err != nil {
			return err
		}
		if r.Identity() != s.Profile.Repository {
			return errors.New("answer policy repository changed")
		}
		r.resourceContext = ctx
		r.resourcePins = s.Resources
		for _, b := range s.Profile.Bindings {
			if b.Policy.ID == q.Policy {
				if err = r.Current(s.Profile.Request, b); err != nil {
					return err
				}
			}
		}
		if q.Answer != nil {
			if err := validateQuestionOriginal(w, q); err != nil {
				return err
			}
			if !value.Equal(q.Answer, a) {
				return errors.New("clarification already answered; original answer is immutable")
			}
			// Reconcile an identical accepted submission without granting new
			// authority, even after its effect has changed the before-state.
			return nil
		}
		for _, b := range s.Profile.Bindings {
			if b.Policy.ID == q.Policy {
				if q.Purpose == "action" {
					if err = r.currentQuestionScope(b, q.Scope, s.Version == 0); err != nil {
						return err
					}
				}
			}
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		original, err := retainAnswer(w, q, a)
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		q.Answer, q.AnswerOriginal = &a, original
		s.Questions[q.ID] = q
		saveState(m, s)
		return nil
	})
}

// CheckWrite conservatively withholds affected source mutation until the full
// action-gate controller exists. Clarification does not waive a human gate.
func CheckWrite(p *Profile, c Context) error {
	if p == nil {
		return nil
	}
	if err := p.Validate(); err != nil {
		return err
	}
	for _, b := range p.Bindings {
		if Matches(b.Policy, c) {
			return fmt.Errorf("binding human gate %s: affected source writes require supported action-gate enforcement", b.Policy.ID)
		}
	}
	return nil
}

// CheckWriteSources also observes current applicability before an enabled effect.
// Unknown evidence cannot remove the accepted restriction.
func CheckWriteSources(p *Profile, r Resolver, c Context) error {
	if p == nil {
		return nil
	}
	if err := p.Validate(); err != nil {
		return err
	}
	for _, b := range p.Bindings {
		relevant, err := r.Relevant(b, c)
		if err != nil {
			return err
		}
		if relevant {
			if err = r.Current(p.Request, b); err != nil {
				return err
			}
			return fmt.Errorf("binding human gate %s: affected source writes require supported action-gate enforcement", b.Policy.ID)
		}
	}
	return nil
}

func canonicalStrings(items []string) []string {
	if items == nil {
		return nil
	}
	out := append([]string{}, items...)
	sort.Strings(out)
	unique := []string{}
	for _, item := range out {
		if len(unique) == 0 || unique[len(unique)-1] != item {
			unique = append(unique, item)
		}
	}
	return unique
}
