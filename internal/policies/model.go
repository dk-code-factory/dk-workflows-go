// Package policies admits restrictive human-decision gates. Interpretations are
// evidence; neither an interpretation nor a clarification grants action authority.
package policies

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Source struct {
	Kind  string `json:"kind"` // request, preference, decision
	ID    string `json:"id,omitempty"`
	Quote string `json:"quote"`
}
type Scope struct {
	Exclusions         []decisions.Selector `json:"exclusions,omitempty"`
	Modes              []string             `json:"modes,omitempty"`
	Tasks              []string             `json:"tasks,omitempty"`
	Paths              []decisions.Selector `json:"paths,omitempty"`
	ChangeKinds        []string             `json:"change_kinds,omitempty"`
	Semantic           string               `json:"semantic,omitempty"`
	DecisionExceptions []string             `json:"decision_exceptions,omitempty"`
}
type Policy struct {
	ID             string `json:"id"`
	Source         Source `json:"source"`
	Instruction    string `json:"instruction"`
	Scope          Scope  `json:"scope"`
	Interpretation string `json:"interpretation"` // structured or semantic
	Evidence       string `json:"evidence,omitempty"`
	Ambiguity      string `json:"ambiguity,omitempty"`
	StopWorkflow   bool   `json:"stop_workflow,omitempty"`
}
type Admission struct {
	Policies []Policy `json:"policies"`
}
type Binding struct {
	Policy    Policy `json:"policy"`
	Authority string `json:"authority"`
	Governing string `json:"governing"`
}
type Profile struct {
	Version    int       `json:"version"`
	Repository string    `json:"repository"`
	Request    string    `json:"request"`
	Bindings   []Binding `json:"bindings"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Decode(raw any, out any) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("extra decision-policy data")
	}
	return nil
}
func (p Policy) Validate() error {
	for _, text := range []string{p.Instruction, p.Source.Quote, p.Evidence, p.Ambiguity, p.Scope.Semantic} {
		if len(text) > 4096 || strings.ContainsRune(text, 0) {
			return errors.New("policy text must be compact excerpts of at most 4096 bytes without NUL")
		}
	}
	if !identifier.MatchString(p.ID) || strings.TrimSpace(p.Instruction) == "" || strings.TrimSpace(p.Source.Quote) == "" {
		return errors.New("policy needs identity, instruction and exact source quote")
	}
	switch p.Source.Kind {
	case "request":
		if p.Source.ID != "" {
			return errors.New("request source has no replacement identity")
		}
	case "preference", "decision":
		if !identifier.MatchString(p.Source.ID) {
			return errors.New("policy source identity required")
		}
	default:
		return errors.New("unsupported policy source")
	}
	if p.Interpretation != "structured" && p.Interpretation != "semantic" {
		return errors.New("policy interpretation must be structured or semantic")
	}
	if p.Interpretation == "semantic" && strings.TrimSpace(p.Evidence) == "" {
		return errors.New("semantic policy requires sourced interpretation evidence")
	}
	for _, task := range p.Scope.Tasks {
		if err := preferences.RelativePath(task, true); err != nil {
			return errors.New("invalid policy task scope")
		}
	}
	for _, sel := range append(append([]decisions.Selector{}, p.Scope.Paths...), p.Scope.Exclusions...) {
		if sel.Kind != "file" && sel.Kind != "directory" && sel.Kind != "glob" {
			return errors.New("invalid policy path selector")
		}
		if err := preferences.RelativePath(sel.Path, sel.Kind == "directory"); err != nil {
			return err
		}
		// Reuse the preference selector contract, including ** component rules.
		_, err := preferences.Record(value.Map{"id": "policy", "owner": value.Map{"type": "user"}, "prompt": "gate", "scope": value.Map{"include": []any{value.Map{"type": sel.Kind, "path": sel.Path}}}})
		if err != nil {
			return err
		}
	}
	for _, mode := range p.Scope.Modes {
		if mode != "implementation" && mode != "review" {
			return errors.New("invalid policy mode")
		}
	}
	for _, kind := range p.Scope.ChangeKinds {
		switch kind {
		case "add", "modify", "delete", "rename", "mode", "refactor", "behavior", "dependency", "configuration", "documentation", "test":
		default:
			return fmt.Errorf("unsupported change kind %q", kind)
		}
	}
	for _, id := range p.Scope.DecisionExceptions {
		if !identifier.MatchString(id) {
			return errors.New("invalid repository-decision exception identity")
		}
	}
	if p.StopWorkflow && (p.Source.Kind != "request" || len(p.Scope.Tasks)+len(p.Scope.Paths)+len(p.Scope.Exclusions)+len(p.Scope.Modes)+len(p.Scope.ChangeKinds)+len(p.Scope.DecisionExceptions) > 0 || p.Scope.Semantic != "" || p.Ambiguity != "") {
		return errors.New("whole-workflow stop requires unambiguous original user authority without scoped triggers")
	}
	return nil
}
func (p *Profile) Validate() error {
	if p == nil || p.Version != 1 || p.Repository == "" || !digest.MatchString(p.Request) || p.Bindings == nil {
		return errors.New("missing or damaged decision-policy profile")
	}
	seen := map[string]bool{}
	for _, b := range p.Bindings {
		if err := b.Policy.Validate(); err != nil {
			return err
		}
		if seen[b.Policy.ID] || !digest.MatchString(b.Governing) || b.Authority == "" {
			return errors.New("damaged policy binding")
		}
		seen[b.Policy.ID] = true
	}
	return nil
}

// Freeze isolates delivered authority from subsequent caller pointer mutation.
func Freeze(p *Profile) (*Profile, error) {
	if p == nil {
		return nil, nil
	}
	var copy Profile
	if err := Decode(p, &copy); err != nil {
		return nil, err
	}
	return &copy, copy.Validate()
}
