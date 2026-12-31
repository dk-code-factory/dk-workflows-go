// Package config reads upstream settings without relocating or rewriting them.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Loader struct{ Locations storage.Locations }
type Effective struct {
	Validation *ValidationProfile `json:"validation_profile"`
	Skill      string             `json:"skill"`
	Options    value.Map          `json:"options"`
	Sources    []string           `json:"sources"`
	Checked    []string           `json:"checked_paths"`
	Provenance map[string]string  `json:"provenance"`
}

var skillPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*:[A-Za-z0-9][A-Za-z0-9_.-]*$`)
var aliases = map[string]string{"dk-workflows:dk-architecture-review": "dk-workflows:dk-alternatives-review", "dk-workflows:dk-pr-review-architect": "dk-workflows:dk-pr-review-alternatives", "dk-workflows:dk-issue-implementation-alternatives": "dk-workflows:dk-issue-alternatives"}

func CanonicalSkill(skill string) string {
	if s := aliases[skill]; s != "" {
		return s
	}
	return skill
}
func ValidateSkill(skill string) error {
	if !skillPattern.MatchString(skill) {
		return errors.New("skill must be fully qualified as plugin:skill")
	}
	return nil
}
func Catalog() []string {
	entries, _ := fs.ReadDir(workflows.Assets, "upstream/codex/skills")
	names := []string{RepoDecisions, ValidationSkill, DevelopSkill}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := fs.Stat(workflows.Assets, "upstream/codex/skills/"+e.Name()+"/config.json"); err == nil {
			names = append(names, "dk-workflows:"+e.Name())
		}
	}
	sort.Strings(names)
	return names
}
func bundled(skill string) bool {
	for _, s := range Catalog() {
		if s == skill {
			return true
		}
	}
	return false
}
func Defaults(skill string) (value.Map, error) {
	skill = CanonicalSkill(skill)
	if skill == DevelopSkill {
		return value.Map{}, nil
	}
	if skill == ValidationSkill {
		return value.Map{}, nil
	}
	if skill == RepoDecisions {
		return decisionDefaults(), nil
	}
	if e := ValidateSkill(skill); e != nil {
		return nil, e
	}
	if !bundled(skill) {
		return value.Map{}, nil
	}
	b, e := workflows.Assets.ReadFile("upstream/codex/skills/" + strings.SplitN(skill, ":", 2)[1] + "/config.json")
	if e != nil {
		return nil, e
	}
	m, e := value.Object(b)
	if e != nil {
		return nil, e
	}
	delete(m, "$schema")
	if skill == "dk-workflows:dk-pr-fix" || skill == "dk-workflows:dk-pr-review" {
		value.Obj(m["permissions"])["dismiss_suggestions"] = false
	}
	return m, ValidateOptions(skill, m)
}
func ValidateOptions(skill string, m value.Map) error {
	if m == nil {
		return errors.New("skill options must be an object")
	}
	if skill == DevelopSkill {
		if len(m) != 0 {
			return errors.New("develop has no skill options; use development permissions and decision_policies")
		}
		return nil
	}
	if skill == ValidationSkill {
		if len(m) != 0 {
			return errors.New("validation controller has no skill options; use structured validation selections")
		}
		return nil
	}
	if skill == RepoDecisions {
		return validateDecisionOptions(m)
	}
	if !bundled(skill) {
		return nil
	}
	return ValidateSchema("codex/skills/"+strings.SplitN(skill, ":", 2)[1]+"/config.schema.json", m)
}
func (l Loader) ScopePath(repository string) (string, error) {
	root, e := l.Locations.Path("config")
	if e != nil {
		return "", e
	}
	name := "user"
	if repository != "" {
		identity := sourceIdentity(repository)
		name = value.MustDigest(identity)
		if !strings.HasPrefix(repository, "path:") {
			// Older explicit remote: invocations used a separate file. Keep
			// that file in place when it is the only existing scope.
			legacy := filepath.Join(root, value.MustDigest("remote:"+identity)+".json")
			if _, err := os.Lstat(legacy); err == nil {
				if _, err := os.Lstat(filepath.Join(root, name+".json")); errors.Is(err, os.ErrNotExist) {
					return legacy, nil
				} else if err != nil {
					return "", err
				}
				return "", fmt.Errorf("conflicting repository configuration scopes for %s and remote:%s", identity, identity)
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
	}
	return filepath.Join(root, name+".json"), nil
}
func normalizeConfiguration(m value.Map) (value.Map, error) {
	m = value.Clone(m).(value.Map)
	defaults := value.Obj(m["skill_defaults"])
	for old, newName := range aliases {
		if oldValue, ok := defaults[old]; ok {
			if n, exists := defaults[newName]; exists && !value.Equal(n, oldValue) {
				return nil, fmt.Errorf("conflicting legacy skill configuration: %s", old)
			}
			defaults[newName] = oldValue
			delete(defaults, old)
		}
	}
	for skill, settings := range defaults {
		options := value.Obj(value.Obj(settings)["options"])
		if options == nil {
			continue
		}
		normalized, e := normalizedOptions(skill, options)
		if e != nil {
			return nil, e
		}
		value.Obj(settings)["options"] = normalized
	}
	for _, raw := range value.Obj(m["processes"]) {
		if permissions := value.Obj(value.Obj(raw)["permissions"]); permissions != nil {
			if e := renamed(permissions, "edit_architecture_decisions", "edit_alternatives_decisions"); e != nil {
				return nil, e
			}
		}
	}
	return m, nil
}
func (l Loader) ReadScope(repository string) (value.Map, string, error) {
	releaseHistory, layoutErr := configlayout.Read(l.Locations)
	if layoutErr != nil {
		return nil, "", layoutErr
	}
	defer releaseHistory()
	return l.readScope(repository)
}
func (l Loader) readScope(repository string) (value.Map, string, error) {
	p, e := l.ScopePath(repository)
	if e != nil {
		return nil, p, e
	}
	m, e := storage.Read(p)
	if errors.Is(e, os.ErrNotExist) {
		return value.Map{}, p, nil
	}
	if e != nil {
		return nil, p, e
	}
	m, e = normalizeConfiguration(m)
	if e != nil {
		return nil, p, e
	}
	if e = ValidateSchema("schemas/config.schema.json", m); e != nil {
		return nil, p, e
	}
	for skill, raw := range value.Obj(m["skill_defaults"]) {
		settings := value.Obj(raw)
		options := value.Obj(settings["options"])
		if options == nil {
			options = value.Map{}
		}
		if e = ValidateOptions(skill, options); e != nil {
			return nil, p, e
		}
	}
	return m, p, nil
}
func mergeOptions(base, layer value.Map) value.Map {
	m := value.Merge(base, layer)
	if p, ok := layer["policy"]; ok {
		m["policy"] = value.Clone(p)
	}
	return m
}
func (l Loader) Effective(skill, repository, upstream string, options value.Map) (Effective, error) {
	releaseHistory, layoutErr := configlayout.Read(l.Locations)
	if layoutErr != nil {
		return Effective{}, layoutErr
	}
	defer releaseHistory()
	// Resolve each validated scope once for this call. Options, routes and the
	// validation profile consume the same snapshot; later calls read fresh bytes.
	type scopeSnapshot struct {
		raw  value.Map
		path string
	}
	snapshots := map[string]scopeSnapshot{}
	readScope := func(scope string) (value.Map, string, error) {
		if snapshot, ok := snapshots[scope]; ok {
			return snapshot.raw, snapshot.path, nil
		}
		raw, path, err := l.readScope(scope)
		if err == nil {
			snapshots[scope] = scopeSnapshot{raw, path}
		}
		return raw, path, err
	}
	skill = CanonicalSkill(skill)
	result := Effective{Skill: skill, Provenance: map[string]string{}, Sources: []string{}, Checked: []string{}}
	defaults, e := Defaults(skill)
	if e != nil {
		return result, e
	}
	result.Options = defaults
	if bundled(skill) && skill != ValidationSkill && skill != DevelopSkill {
		p := "embedded:codex/skills/" + strings.SplitN(skill, ":", 2)[1]
		result.Sources = []string{p + "/config.json", p + "/config.schema.json"}
		result.Checked = append(result.Checked, result.Sources...)
		for k := range defaults {
			result.Provenance[k] = result.Sources[0]
		}
	}
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	routes := value.Map{}
	if skill == "dk-workflows:dk-pr-iter" {
		for _, s := range Catalog() {
			routes[strings.TrimPrefix(s, "dk-workflows:dk-")] = value.Map{"skill": s, "options": value.Map{}, "required": true}
		}
		for _, scope := range scopes {
			raw, _, e := readScope(scope)
			if e != nil {
				return result, e
			}
			for name, process := range value.Obj(raw["processes"]) {
				if coordinator, ok := value.Obj(process)["coordinator"]; ok {
					routes[name] = coordinator
				}
			}
		}
	}
	for _, scope := range scopes {
		domain, paths, e := l.domain(skill, scope)
		if e != nil {
			return result, e
		}
		result.Checked = append(result.Checked, paths...)
		if len(domain) > 0 {
			if e = ValidateOptions(skill, domain); e != nil {
				return result, e
			}
			result.Options = mergeOptions(result.Options, domain)
			result.Sources = append(result.Sources, paths...)
			for k := range domain {
				result.Provenance[k] = paths[len(paths)-1]
			}
		}
		raw, path, e := readScope(scope)
		if e != nil {
			return result, e
		}
		result.Checked = append(result.Checked, path)
		if len(raw) == 0 {
			continue
		}
		result.Sources = append(result.Sources, path)
		process := strings.TrimPrefix(skill, "dk-workflows:dk-")
		legacy := value.Obj(value.Obj(raw["processes"])[process])
		layer := value.Map{}
		for _, k := range []string{"limits", "permissions", "finalizers"} {
			if v, ok := legacy[k]; ok {
				if _, supported := defaults[k]; supported {
					layer[k] = v
				}
			}
		}
		if skill == "dk-workflows:dk-pr-iter" {
			if personal, ok := value.Obj(raw["accounts"])["personal"]; ok {
				layer["personal_accounts"] = personal
			}
			if legacyRoutes := value.Obj(legacy["routes"]); legacyRoutes != nil {
				mapped := value.Map{}
				for k, v := range legacyRoutes {
					process := value.String(v)
					coordinator, ok := routes[process]
					if !ok {
						return result, errors.New("legacy route selects unknown process")
					}
					mapped[k] = coordinator
				}
				layer["routes"] = mapped
			}
		}
		shared := value.Obj(value.Obj(value.Obj(raw["skill_defaults"])[skill])["options"])
		if skill == "dk-workflows:dk-issue-alternatives" || skill == "dk-workflows:dk-pr-alternatives" {
			shared, e = alternativesSettings(value.Obj(raw["skill_defaults"]), skill)
			if e != nil {
				return result, e
			}
		}
		layer = mergeOptions(layer, shared)
		if e = ValidateOptions(skill, layer); e != nil {
			return result, e
		}
		result.Options = mergeOptions(result.Options, layer)
		for k := range layer {
			result.Provenance[k] = path
		}
	}
	if options == nil {
		options = value.Map{}
	}
	options, e = normalizedOptions(skill, options)
	if e != nil {
		return result, e
	}
	if e = ValidateOptions(skill, options); e != nil {
		return result, e
	}
	result.Options = mergeOptions(result.Options, options)
	for k := range options {
		result.Provenance[k] = "invocation"
	}
	if e = ValidateOptions(skill, result.Options); e != nil {
		return result, e
	}
	if e = checkSemanticOptions(skill, result.Options); e != nil {
		return result, e
	}
	result.Checked, result.Sources = unique(result.Checked), unique(result.Sources)
	profile, err := l.validation(repository, upstream, nil, readScope)
	if err != nil {
		return result, err
	}
	result.Validation = &profile
	return result, nil
}
func (l Loader) domain(skill, repository string) (value.Map, []string, error) {
	identity := "user"
	if repository != "" {
		identity = repository
		if !strings.HasPrefix(repository, "path:") {
			identity = "remote:" + sourceIdentity(repository)
		}
	}
	var path, domain string
	switch skill {
	case "dk-workflows:dk-pr-split":
		domain = "pr-size"
	case "dk-workflows:dk-commit-split":
		domain = "commit-policy"
	case "dk-workflows:dk-pr-fix":
		domain = "completion"
	default:
		return value.Map{}, nil, nil
	}
	var e error
	if domain == "completion" {
		path, e = l.Locations.Path("completion")
		if identity == "user" {
			path = filepath.Join(path, "user.txt")
		} else {
			path = filepath.Join(path, "repositories", value.Hash([]byte(identity))[:24]+".txt")
		}
	} else {
		path, e = l.Locations.Path("policies")
		if identity != "user" {
			path = filepath.Join(path, value.Hash([]byte(identity))[:24])
		} else if domain == "pr-size" {
			path = filepath.Join(path, "user")
		}
		path = filepath.Join(path, domain+".json")
	}
	if e != nil {
		return nil, nil, e
	}
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return value.Map{}, []string{path}, nil
	}
	if e != nil {
		return nil, nil, e
	}
	if domain == "completion" {
		if !value.Text(string(b)) {
			return nil, nil, fmt.Errorf("damaged completion instructions: %s", path)
		}
		return value.Map{"completion_instructions": string(b)}, []string{path}, nil
	}
	m, e := value.Object(b)
	if e != nil {
		return nil, nil, e
	}
	if domain == "commit-policy" {
		return value.Map{"policy": m}, []string{path}, nil
	}
	if len(m) != 3 || !value.Equal(m["schema_version"], 1) || m["identity"] != identity || value.Obj(m["pr_size"]) == nil {
		return nil, nil, errors.New("damaged saved PR size policy")
	}
	return value.Obj(m["pr_size"]), []string{path}, nil
}
