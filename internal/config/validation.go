package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ValidationOptions is a Go-owned extension to the pinned upstream settings.
// Constraints accumulate across scopes: a repository cannot erase a sourced
// user restriction by selecting another broad-check location.
const ValidationSkill = "dk-workflows:dk-validation"

type GoTestSelection struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

var GoTestName = regexp.MustCompile(`^Test([A-Z0-9_][A-Za-z0-9_]*)?$`)

func (t GoTestSelection) Validate() error {
	if !utf8.ValidString(t.Path) || filepath.IsAbs(t.Path) || filepath.ToSlash(filepath.Clean(t.Path)) != t.Path || strings.HasPrefix(t.Path, "../") || strings.ContainsAny(t.Path, "\\\x00") || !strings.HasSuffix(t.Path, "_test.go") || !GoTestName.MatchString(t.Name) {
		return errors.New("Go test selection requires a clean relative _test.go file and exact recognized Test function")
	}
	for _, part := range strings.Split(t.Path, "/") {
		if part == ".git" {
			return errors.New("Go test selection cannot select Git administrative data")
		}
	}
	return nil
}

type ValidationOptions struct {
	BroadLocation string            `json:"broad_location,omitempty"`
	TargetedTests []GoTestSelection `json:"targeted_tests,omitempty"`
	Constraints   []string          `json:"constraints,omitempty"`
}

type ValidationReference struct {
	Source      string `json:"source"`
	Fingerprint string `json:"fingerprint"`
}
type ValidationConstraint struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// ValidationProfile retains only consumed policy references, not settings or
// conversations. The accepted request remains the authority for user prose.
type ValidationProfile struct {
	TargetedTests  []GoTestSelection      `json:"targeted_tests,omitempty"`
	TestProvenance string                 `json:"test_provenance,omitempty"`
	Version        int                    `json:"version"`
	BroadLocation  string                 `json:"broad_location"`
	Provenance     string                 `json:"provenance"`
	Constraints    []ValidationConstraint `json:"constraints"`
	References     []ValidationReference  `json:"references"`
	Repository     string                 `json:"repository"`
	Upstream       string                 `json:"upstream"`
	UserRequest    string                 `json:"user_request,omitempty"`
}

func ValidationSchema() value.Map {
	return value.Map{"type": "object", "properties": value.Map{
		"broad_location": value.Map{"type": "string", "enum": []any{"ci", "local"}},
		"targeted_tests": value.Map{"type": "array", "maxItems": 64, "uniqueItems": true, "items": value.Map{"type": "object", "properties": value.Map{"path": value.Map{"type": "string"}, "name": value.Map{"type": "string", "pattern": GoTestName.String()}}, "required": []any{"path", "name"}, "additionalProperties": false}},
		"constraints":    value.Map{"type": "array", "uniqueItems": true, "items": value.Map{"type": "string", "enum": []any{"no_local_broad"}}},
	}, "additionalProperties": false}
}

func DecodeValidation(raw any) (*ValidationOptions, error) {
	if raw == nil {
		return nil, errors.New("validation must be an object")
	}
	m := value.Obj(raw)
	if m == nil {
		return nil, errors.New("validation must be an object")
	}
	for key := range m {
		if key != "broad_location" && key != "constraints" && key != "targeted_tests" {
			return nil, fmt.Errorf("unknown validation field %s", key)
		}
	}
	if v, exists := m["broad_location"]; exists {
		if text, ok := v.(string); !ok || text == "" {
			return nil, errors.New("broad_location requires ci or local")
		}
	}
	if v, exists := m["constraints"]; exists {
		if _, ok := v.([]any); !ok {
			return nil, errors.New("validation constraints must be an array")
		}
	}
	if raw, exists := m["targeted_tests"]; exists {
		list, ok := raw.([]any)
		if !ok {
			return nil, errors.New("targeted_tests must be an array")
		}
		for _, item := range list {
			v := value.Obj(item)
			if len(v) != 2 || v["path"] == nil || v["name"] == nil {
				return nil, errors.New("Go test selections require only path and name")
			}
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var options ValidationOptions
	if err = json.Unmarshal(b, &options); err != nil {
		return nil, err
	}
	return &options, options.Validate()
}
func (o *ValidationOptions) Validate() error {
	if o == nil {
		return nil
	}
	if o.BroadLocation != "" && o.BroadLocation != "ci" && o.BroadLocation != "local" {
		return errors.New("validation broad_location must be ci or local")
	}
	seen := map[string]bool{}
	if o.TargetedTests != nil && len(o.TargetedTests) == 0 {
		return errors.New("targeted_tests requires at least one exact Go test selection")
	}
	if len(o.TargetedTests) > 64 {
		return errors.New("too many selected Go tests")
	}
	for _, test := range o.TargetedTests {
		if err := test.Validate(); err != nil {
			return err
		}
		key := test.Path + ":" + test.Name
		if seen[key] {
			return errors.New("duplicate selected Go test")
		}
		seen[key] = true
	}
	seen = map[string]bool{}
	for _, c := range o.Constraints {
		if c != "no_local_broad" || seen[c] {
			return errors.New("unsupported or duplicate validation constraint")
		}
		seen[c] = true
	}
	return nil
}

var validationDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (p *ValidationProfile) Validate() error {
	if p == nil || p.Version != 1 || (p.BroadLocation != "ci" && p.BroadLocation != "local") || p.Provenance == "" || p.Constraints == nil || len(p.References) == 0 {
		return errors.New("missing or unsupported validation profile; preserve accepted policy")
	}
	seen := map[string]bool{}
	for _, r := range p.References {
		if r.Source == "" || !validationDigest.MatchString(r.Fingerprint) {
			return errors.New("damaged validation policy reference")
		}
		if seen[r.Source] {
			return errors.New("duplicate validation policy reference")
		}
		seen[r.Source] = true
	}
	for _, c := range p.Constraints {
		if c.Kind != "no_local_broad" || !seen[c.Source] {
			return errors.New("damaged validation constraint")
		}
	}
	if p.TargetedTests != nil {
		if !seen[p.TestProvenance] {
			return errors.New("damaged selected-test provenance")
		}
		if err := (&ValidationOptions{TargetedTests: p.TargetedTests}).Validate(); err != nil {
			return err
		}
	} else if p.TestProvenance != "" {
		return errors.New("selected-test evidence is missing")
	}
	if !seen[p.Provenance] || p.UserRequest != "" && !validationDigest.MatchString(p.UserRequest) {
		return errors.New("damaged validation policy provenance")
	}
	return nil
}
func DecodeValidationProfile(raw any) (*ValidationProfile, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var p ValidationProfile
	if err = d.Decode(&p); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, errors.New("extra validation profile data")
	}
	return &p, p.Validate()
}

func (l Loader) Validation(repository, upstream string, invocation *ValidationOptions) (ValidationProfile, error) {
	releaseHistory, layoutErr := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if layoutErr != nil {
		return ValidationProfile{}, layoutErr
	}
	defer releaseHistory()
	return l.validation(repository, upstream, invocation, l.readScope)
}

// validation uses the caller's per-resolution scope snapshot, never a cross-call cache.
func (l Loader) validation(repository, upstream string, invocation *ValidationOptions, readScope func(string) (value.Map, string, error)) (ValidationProfile, error) {
	p := ValidationProfile{Version: 1, BroadLocation: "ci", Provenance: "default:validation", Constraints: []ValidationConstraint{}, References: []ValidationReference{}, Repository: repository, Upstream: upstream}
	apply := func(source string, o *ValidationOptions) error {
		if err := o.Validate(); err != nil {
			return err
		}
		p.References = append(p.References, ValidationReference{source, value.MustDigest(broadPolicy(o))})
		if o == nil {
			return nil
		}
		if o.TargetedTests != nil {
			p.TargetedTests = append([]GoTestSelection{}, o.TargetedTests...)
			p.TestProvenance = source
		}
		if o.BroadLocation != "" {
			p.BroadLocation, p.Provenance = o.BroadLocation, source
		}
		for _, c := range o.Constraints {
			p.Constraints = append(p.Constraints, ValidationConstraint{c, source})
		}
		return nil
	}
	if err := apply("default:validation", &ValidationOptions{BroadLocation: "ci"}); err != nil {
		return p, err
	}
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	visited := map[string]bool{}
	for _, scope := range scopes {
		raw, path, err := readScope(scope)
		if err != nil {
			return p, err
		}
		if visited[path] {
			continue
		}
		visited[path] = true
		var options *ValidationOptions
		if v, exists := raw["validation"]; exists {
			options, err = DecodeValidation(v)
			if err != nil {
				return p, err
			}
		}
		if err = apply(path, options); err != nil {
			return p, err
		}
	}
	if err := apply("invocation", invocation); err != nil {
		return p, err
	}
	return p, nil
}

// CheckValidation compares only consumed validation settings. Unrelated settings
// changes do not revoke this capability. It never updates the accepted profile.
func (l Loader) CheckValidation(p *ValidationProfile, invocation *ValidationOptions) error {
	if err := p.Validate(); err != nil {
		return err
	}
	current, err := l.Validation(p.Repository, p.Upstream, invocation)
	if err != nil {
		return err
	}
	current.UserRequest = p.UserRequest
	// Older profiles encoded targeted-only scopes as an empty object.
	// Compare both forms as absent without rewriting retained references.
	accepted := *p
	accepted.References = append([]ValidationReference(nil), p.References...)
	empty, absent := value.MustDigest(ValidationOptions{}), value.MustDigest(nil)
	for i, ref := range accepted.References {
		if ref.Fingerprint == empty {
			accepted.References[i].Fingerprint = absent
		}
	}
	accepted.TargetedTests, current.TargetedTests = nil, nil
	accepted.TestProvenance, current.TestProvenance = "", ""
	if !value.Equal(accepted, current) {
		return errors.New("validation policy changed; execution permission needs-refresh")
	}
	return nil
}

func broadPolicy(o *ValidationOptions) any {
	if o == nil || o.BroadLocation == "" && len(o.Constraints) == 0 {
		return nil
	}
	return ValidationOptions{BroadLocation: o.BroadLocation, Constraints: o.Constraints}
}
