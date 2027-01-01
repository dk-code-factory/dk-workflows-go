package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type SourcePolicy struct {
	Mode    string   `json:"mode"`
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

func sourceIdentity(s string) string {
	if strings.HasPrefix(s, "path:") {
		return s
	}
	return strings.ToLower(strings.TrimPrefix(s, "remote:"))
}
func sourceRelative(s string) bool {
	return utf8.ValidString(s) && s != "." && s != ".." && s != "" && !filepath.IsAbs(s) && filepath.ToSlash(filepath.Clean(s)) == s && !strings.HasPrefix(s, "../") && !strings.ContainsAny(s, "\\\x00")
}
func decodeSourcePolicy(repository string, raw value.Map) (SourcePolicy, error) {
	p := SourcePolicy{Mode: "all", Include: []string{}, Exclude: []string{}}
	policy, hasPolicy := raw["policy"]
	if len(raw) != 3 || !hasPolicy || !value.Equal(raw["version"], 1) || raw["repository"] != sourceIdentity(repository) {
		return p, errors.New("malformed/newer repository instruction source policy")
	}
	if policy == nil {
		return p, nil
	}
	m := value.Obj(policy)
	if len(m) != 3 {
		return p, errors.New("instruction source policy requires mode/include/exclude")
	}
	p.Mode = value.String(m["mode"])
	if p.Mode != "all" && p.Mode != "human" && p.Mode != "custom" {
		return p, errors.New("unknown instruction source mode")
	}
	seen := map[string]bool{}
	for _, key := range []string{"include", "exclude"} {
		list, ok := m[key].([]any)
		if !ok {
			return p, errors.New("instruction source paths must be arrays")
		}
		paths := []string{}
		for _, v := range list {
			s, ok := v.(string)
			if !ok || !sourceRelative(s) || seen[s] {
				return p, errors.New("invalid, duplicate or conflicting instruction source path")
			}
			seen[s] = true
			paths = append(paths, s)
		}
		sort.Strings(paths)
		if key == "include" {
			p.Include = paths
		} else {
			p.Exclude = paths
		}
	}
	return p, nil
}
func sourceKind(path string) string {
	path = strings.ToLower(filepath.ToSlash(path))
	name := filepath.Base(path)
	for _, n := range []string{"agents.md", "agents.override.md", "claude.md", "claude.local.md", "copilot-instructions.md", ".cursorrules"} {
		if name == n {
			return "automation"
		}
	}
	if strings.HasSuffix(name, ".instructions.md") {
		return "automation"
	}
	prose := guidanceDocument(name)
	if (strings.HasPrefix(path, ".cursor/rules/") || strings.HasPrefix(path, ".claude/rules/")) && (prose || filepath.Ext(name) == ".mdc") {
		return "automation"
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	for _, prefix := range []string{"contributing", "development", "developing", "hacking"} {
		// Exact extensionless conventional names remain instructions. Other
		// variants need a document format and a word boundary, not an arbitrary
		// code/asset name that happens to share the prefix.
		if name == prefix || prose && (stem == prefix || strings.HasPrefix(stem, prefix+"-") || strings.HasPrefix(stem, prefix+"_") || strings.HasPrefix(stem, prefix+".")) {
			return "human"
		}
	}
	for _, part := range []string{"development", "developer", "developers", "contributing"} {
		if prose && strings.Contains("/"+path, "/docs/") && strings.Contains("/"+filepath.Dir(path)+"/", "/"+part+"/") {
			return "human"
		}
	}
	return ""
}

// Automatic discovery recognizes document formats, not arbitrary repository
// assets. Content and file safety are still checked by readSetupSource; explicit
// source includes bypass classification, never those checks.
func guidanceDocument(name string) bool {
	if name == "readme" {
		return true
	}
	switch filepath.Ext(name) {
	case ".md", ".markdown", ".mdown", ".mkd", ".mdx", ".rst", ".rest", ".txt", ".text", ".adoc", ".asciidoc", ".org", ".rdoc", ".html", ".htm", ".wiki":
		return true
	}
	return false
}

type SetupSource struct {
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	Scope       string `json:"scope"`
	Selected    bool   `json:"selected"`
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Text        string `json:"text,omitempty"`
	Error       string `json:"error,omitempty"`
}
type SetupRequirement struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Required    bool     `json:"required"`
	Skills      []string `json:"skills,omitempty"`
	Source      string   `json:"source"`
	Status      string   `json:"status"`
	Error       string   `json:"error,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
}
type SetupInventory struct {
	Repository      string             `json:"repository"`
	Upstream        string             `json:"upstream"`
	Directory       string             `json:"directory"`
	Complete        bool               `json:"complete"`
	Policy          SourcePolicy       `json:"source_policy"`
	PolicySaved     bool               `json:"source_policy_saved"`
	PolicySource    string             `json:"policy_source"`
	Sources         []SetupSource      `json:"guidance"`
	Ancestors       []SetupSource      `json:"host_ancestor_guidance"`
	DomainSettings  []value.Map        `json:"domain_settings"`
	Settings        []Effective        `json:"effective_settings"`
	Scopes          []value.Map        `json:"configuration_scopes"`
	Validation      *ValidationProfile `json:"validation_profile"`
	Recipes         []value.Map        `json:"validation_recipes"`
	Environment     []SetupRequirement `json:"environment"`
	Integrations    []SetupRequirement `json:"integrations"`
	Unresolved      []value.Map        `json:"unresolved"`
	HostLimitations string             `json:"host_limitations"`
}

func (i *SetupInventory) unresolved(kind, source, reason string, skills []string) {
	i.Complete = false
	i.Unresolved = append(i.Unresolved, value.Map{"kind": kind, "source": source, "reason": reason, "skills": skills})
}

// InspectSetup is read-only, including on clean or damaged private state. It
// never converts unavailable settings/evidence to an effective empty scope.
func (l Loader) InspectSetup(ctx context.Context, directory, repository, upstream string, invocation *ValidationOptions) (SetupInventory, error) {
	return l.inspectSetup(ctx, directory, repository, upstream, invocation, true, true)
}

// InspectGoverningSetup omits manifest expansion and effective-settings reports.
// The snapshot is command-local; callers may share it across one admission batch.
func (l Loader) InspectGoverningSetup(ctx context.Context, directory, repository, upstream string, invocation *ValidationOptions) (SetupInventory, error) {
	return l.inspectSetup(ctx, directory, repository, upstream, invocation, false, true)
}

// InspectSetupRequirements serves broker-only isolated workers. They consume
// required capabilities/configuration, never ambient repository guidance.
func (l Loader) InspectSetupRequirements(ctx context.Context, directory, repository, upstream string, invocation *ValidationOptions) (SetupInventory, error) {
	return l.inspectSetup(ctx, directory, repository, upstream, invocation, false, false)
}

type SetupWork struct {
	Discoveries              int
	Entries                  int
	ManifestReads            int
	Projections              int
	ProjectionPaths          int
	ProjectionSteps          int
	ProjectionDirectoryReads int
}
type setupWorkObserver struct{}

// WithSetupWorkObserver exposes deterministic work counts to trusted Go callers.
// It neither changes discovery/projection nor retains telemetry.
func WithSetupWorkObserver(ctx context.Context, observe func(SetupWork)) context.Context {
	return context.WithValue(ctx, setupWorkObserver{}, observe)
}

func (l Loader) inspectSetup(ctx context.Context, directory, repository, upstream string, invocation *ValidationOptions, full, guidance bool) (SetupInventory, error) {
	releaseHistory, layoutErr := configlayout.Read(l.Locations, configlayout.Scopes(repository, "", "completion")...)
	if layoutErr != nil {
		return SetupInventory{}, layoutErr
	}
	defer releaseHistory()
	work := SetupWork{}
	if guidance {
		work.Discoveries = 1
	}
	defer func() { observeSetupWork(ctx, work) }()
	i := SetupInventory{Repository: repository, Upstream: upstream, Complete: true, Policy: SourcePolicy{"all", []string{}, []string{}}, Sources: []SetupSource{}, Ancestors: []SetupSource{}, Settings: []Effective{}, DomainSettings: []value.Map{}, Scopes: []value.Map{}, Recipes: []value.Map{}, Environment: []SetupRequirement{}, Integrations: []SetupRequirement{}, Unresolved: []value.Map{}, HostLimitations: "Host instructions cannot be unloaded; ancestor inventory covers AGENTS.md only. Source choice grants no permissions. Text retains its documented scope and conditions."}
	root, err := guidanceRoot(ctx, directory)
	if err != nil {
		return i, err
	}
	i.Directory = root
	setup := value.Map{}
	provenance := map[string]string{}
	configuredSkills := map[string]bool{}
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	for _, scope := range scopes {
		raw, path, e := l.readScope(scope)
		entry := value.Map{"scope": scope, "path": path, "status": "available"}
		if e != nil {
			entry["status"] = "unavailable"
			entry["error"] = e.Error()
			i.unresolved("configuration", path, e.Error(), nil)
		} else {
			original, e := rawScope(path)
			if e != nil {
				return i, e
			}
			entry["fingerprint"] = value.MustDigest(original)
			if _, e = os.Stat(path); errors.Is(e, os.ErrNotExist) {
				entry["status"] = "absent"
			}
			for skill := range value.Obj(raw["skill_defaults"]) {
				configuredSkills[skill] = true
			}
			ext := value.Obj(value.Obj(raw["extensions"])["repository_setup"])
			if v, exists := value.Obj(raw["extensions"])["repository_setup"]; exists {
				if e = validateSetupExtension(v); e != nil {
					i.unresolved("setup-configuration", path, e.Error(), nil)
				} else {
					setup = value.Merge(setup, ext)
					for k := range ext {
						provenance[k] = path
					}
				}
			}
		}
		if full {
			for _, skill := range []string{"dk-workflows:dk-pr-split", "dk-workflows:dk-commit-split", "dk-workflows:dk-pr-fix"} {
				settings, paths, domainErr := l.domain(skill, scope)
				if domainErr != nil {
					i.DomainSettings = append(i.DomainSettings, value.Map{"scope": scope, "skill": skill, "status": "unavailable", "error": domainErr.Error()})
					i.unresolved("domain-settings", skill+":"+scope, domainErr.Error(), []string{skill})
				} else if len(settings) > 0 {
					i.DomainSettings = append(i.DomainSettings, value.Map{"scope": scope, "skill": skill, "paths": paths, "options": settings, "status": "available"})
					configuredSkills[skill] = true
				}
			}
		}
		i.Scopes = append(i.Scopes, entry)
	}
	if guidance && repository != "" {
		policyPath, e := l.admissionPath(repository, "instruction-sources")
		if e != nil {
			return i, e
		}
		i.PolicySource = policyPath
		policyRaw, e := storage.Read(policyPath)
		if e == nil {
			var policy SourcePolicy
			policy, e = decodeSourcePolicy(repository, policyRaw)
			if e == nil {
				i.Policy = policy
				i.PolicySaved = policyRaw["policy"] != nil
			}
		}
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			i.unresolved("source-policy", policyPath, e.Error(), nil)
		}
	} else {
		i.PolicySource = "default:instruction-sources"
	}
	skills := []string{}
	for skill := range configuredSkills {
		skills = append(skills, skill)
	}
	sort.Strings(skills)
	if full {
		for _, skill := range skills {
			settings, e := l.Effective(skill, repository, upstream, nil)
			if e != nil {
				i.unresolved("effective-settings", skill, e.Error(), []string{skill})
			} else {
				i.Settings = append(i.Settings, settings)
			}
		}
	}
	if guidance {
		if err := i.discoverGuidance(ctx, root, full, &work); err != nil {
			return i, err
		}
	}
	if profile, e := l.Validation(repository, upstream, invocation); e != nil {
		i.unresolved("validation", "effective validation", e.Error(), nil)
	} else {
		i.Validation = &profile
		for _, test := range profile.TargetedTests {
			i.Recipes = append(i.Recipes, value.Map{"kind": "selected-go-test", "path": test.Path, "name": test.Name, "source": profile.TestProvenance, "location": "targeted-local"})
		}
	}
	for _, field := range []string{"environment", "integrations"} {
		for _, raw := range value.List(setup[field]) {
			m := value.Obj(raw)
			r := SetupRequirement{Name: value.String(m["name"]), Kind: value.String(m["kind"]), Required: value.Bool(m["required"]), Source: provenance[field], Status: "unavailable"}
			for _, skill := range value.List(m["skills"]) {
				r.Skills = append(r.Skills, value.String(skill))
			}
			switch r.Kind {
			case "executable":
				if _, e := exec.LookPath(r.Name); e == nil {
					r.Status = "available"
				} else {
					r.Error = e.Error()
				}
			case "environment":
				if os.Getenv(r.Name) != "" {
					r.Status = "available"
				} else {
					r.Error = "environment variable is not set (values are never inventoried)"
				}
			case "file":
				s := readSetupSource(root, r.Name, "environment", false)
				r.Status = s.Status
				if s.Status == "inspected" {
					r.Status = "available"
				}
				r.Error = s.Error
				r.Fingerprint = s.Fingerprint
			case "capability":
				r.Error = "capability represented; adapter/preflight is unavailable (phase 3)"
			}
			if r.Required && r.Status != "available" {
				i.unresolved(field, r.Source+":"+r.Name, r.Error, r.Skills)
			}
			if field == "environment" {
				i.Environment = append(i.Environment, r)
			} else {
				i.Integrations = append(i.Integrations, r)
			}
		}
	}
	if refresh := value.Obj(setup["guidance_refresh"]); guidance && refresh != nil && refresh["status"] == "failed" {
		i.unresolved("guidance-refresh", value.String(refresh["source"]), value.String(refresh["error"]), nil)
	}
	return i, nil
}

func readSetupSource(root, name, kind string, selected bool) SetupSource {
	s := SetupSource{Path: name, Kind: kind, Scope: filepath.ToSlash(filepath.Dir(name)), Selected: selected, Status: "unavailable"}
	base := strings.ToLower(filepath.Base(name))
	if base != "agents.md" && base != "agents.override.md" && base != "claude.md" && base != "claude.local.md" {
		s.Scope = "."
	}
	path := filepath.Join(root, name)
	resolved, e := filepath.EvalSymlinks(path)
	if e == nil {
		rel, err := filepath.Rel(root, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			e = errors.New("source escapes checkout")
		}
	}
	if e == nil {
		var info fs.FileInfo
		info, e = os.Lstat(path)
		if e == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
			e = errors.New("unsafe source symlink or non-regular file")
		}
		if e == nil && info.Size() > 1024*1024 {
			e = errors.New("source exceeds 1 MiB inventory limit")
		}
	}
	if e == nil {
		var b []byte
		b, _, e = storage.ReadRegular(resolved, 1024*1024)
		if e == nil {
			current, err := filepath.EvalSymlinks(path)
			if err != nil || current != resolved {
				e = errors.New("source changed during read")
			}
		}
		if e == nil {
			if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
				e = errors.New("source is not UTF-8 text")
			} else {
				s.Status = "inspected"
				s.Fingerprint = value.Hash(b)
				s.Text = string(b)
			}
		}
	}
	if e != nil {
		s.Error = e.Error()
	}
	return s
}
func validateSetupExtension(v any) error {
	m := value.Obj(v)
	if m == nil || !value.Equal(m["version"], 1) {
		return errors.New("malformed/newer repository_setup extension")
	}
	for key, raw := range m {
		switch key {
		case "version":
		case "environment", "integrations":
			items, ok := raw.([]any)
			if !ok {
				return errors.New("setup requirements must be arrays")
			}
			for _, item := range items {
				r := value.Obj(item)
				if r == nil || !value.Text(r["name"]) {
					return errors.New("setup requirement needs name")
				}
				if _, ok := r["required"].(bool); !ok {
					return errors.New("setup requirement needs required boolean")
				}
				kind := value.String(r["kind"])
				if kind != "executable" && kind != "environment" && kind != "file" && kind != "capability" {
					return errors.New("unsupported setup requirement kind")
				}
				if kind == "file" && !sourceRelative(value.String(r["name"])) {
					return errors.New("setup file must be repository relative")
				}
				if kind == "executable" && strings.ContainsAny(value.String(r["name"]), "/\\") {
					return errors.New("setup executable must be a PATH name")
				}
				for k, x := range r {
					if k == "skills" {
						xs, ok := x.([]any)
						if !ok {
							return errors.New("setup skills must be an array")
						}
						for _, s := range xs {
							if err := ValidateSkill(value.String(s)); err != nil {
								return err
							}
						}
					} else if k != "kind" && k != "name" && k != "required" {
						return fmt.Errorf("unknown setup requirement field %s", k)
					}
				}
			}
		case "guidance_refresh":
			if raw == nil {
				continue
			}
			r := value.Obj(raw)
			if len(r) != 3 || r["status"] != "failed" || !value.Text(r["source"]) || !value.Text(r["error"]) {
				return errors.New("guidance_refresh must retain failed status, source and error; clear only after explicit refresh")
			}
		default:
			return fmt.Errorf("unknown repository_setup field %s", key)
		}
	}
	return nil
}

// Governing returns only selected live guidance, requirements and blockers for
// this skill. Excluded evidence and unrelated optional capabilities are omitted.
func (i SetupInventory) Governing(skill string) (value.Map, error) { return i.GoverningFor(skill, nil) }
func (i SetupInventory) GoverningFor(skill string, paths *[]string) (value.Map, error) {
	return i.GoverningForContext(context.Background(), skill, paths, false)
}
func (i SetupInventory) GoverningDeliveryFor(skill string, paths *[]string) (value.Map, error) {
	return i.GoverningForContext(context.Background(), skill, paths, true)
}

func observeSetupWork(ctx context.Context, work SetupWork) {
	if observe, ok := ctx.Value(setupWorkObserver{}).(func(SetupWork)); ok {
		observe(work)
	}
}

// GoverningForContext projects one fresh inventory with a command-local path
// index. Ancestor membership replaces the source-by-expanded-path product;
// directory probes are memoized only for selected ancestors of guidance scopes.
func (i SetupInventory) GoverningForContext(ctx context.Context, skill string, paths *[]string, delivery bool) (value.Map, error) {
	work := SetupWork{Projections: 1}
	defer func() { observeSetupWork(ctx, work) }()
	ancestorNames, selectedNames := map[string]bool{}, map[string]bool{}
	directories, probed := map[string]bool{}, map[string]bool{}
	if paths != nil {
		for _, path := range *paths {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			work.ProjectionPaths++
			p := filepath.ToSlash(path)
			selectedNames[p] = true
			for {
				work.ProjectionSteps++
				if ancestorNames[p] {
					break
				}
				ancestorNames[p] = true
				if p == "." {
					break
				}
				p = filepath.ToSlash(filepath.Dir(p))
			}
		}
	}
	applies := func(scope string) bool {
		work.ProjectionSteps++
		if paths == nil || scope == "." || ancestorNames[scope] {
			return true
		}
		for p := filepath.ToSlash(filepath.Dir(scope)); p != "."; p = filepath.ToSlash(filepath.Dir(p)) {
			work.ProjectionSteps++
			if !selectedNames[p] {
				continue
			}
			if !probed[p] {
				work.ProjectionDirectoryReads++
				info, err := os.Stat(filepath.Join(i.Directory, filepath.FromSlash(p)))
				directories[p] = err == nil && info.IsDir()
				probed[p] = true
			}
			if directories[p] {
				return true
			}
		}
		return false
	}
	selected := []SetupSource{}
	replyBoundary := skill == "dk-workflows:dk-pr-feedback-reply"
	for _, s := range i.Sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.Selected && !replyBoundary && applies(s.Scope) {
			if !delivery {
				s.Text = ""
			}
			selected = append(selected, s)
		}
	}
	selectedPaths := map[string]bool{}
	for _, s := range selected {
		selectedPaths[s.Path] = true
	}
	blockers := []value.Map{}
	for _, b := range i.Unresolved {
		if replyBoundary {
			switch b["kind"] {
			case "guidance", "source-policy", "discovery", "ancestor-guidance", "guidance-refresh":
				continue
			}
		}
		if b["kind"] == "guidance" && !selectedPaths[value.String(b["source"])] {
			continue
		}
		skills := b["skills"]
		if skills == nil {
			blockers = append(blockers, b)
			continue
		}
		xs, ok := skills.([]string)
		if !ok || len(xs) == 0 {
			blockers = append(blockers, b)
			continue
		}
		for _, s := range xs {
			if s == skill {
				blockers = append(blockers, b)
				break
			}
		}
	}
	if len(blockers) > 0 {
		return nil, fmt.Errorf("repository setup blocks %s: %v", skill, blockers)
	}
	requirements := []SetupRequirement{}
	for _, items := range [][]SetupRequirement{i.Environment, i.Integrations} {
		for _, r := range items {
			applicable := len(r.Skills) == 0
			for _, s := range r.Skills {
				applicable = applicable || s == skill
			}
			if applicable && r.Required {
				requirements = append(requirements, r)
			}
		}
	}
	if replyBoundary {
		if len(requirements) == 0 {
			return nil, nil
		}
		raw, err := value.Canonical(value.Map{"requirements": requirements})
		if err != nil {
			return nil, err
		}
		return value.Object(raw)
	}
	if len(selected) == 0 && len(i.Ancestors) == 0 && len(requirements) == 0 && !i.PolicySaved {
		return nil, nil
	}
	ancestors := append([]SetupSource{}, i.Ancestors...)
	if !delivery {
		for index := range ancestors {
			ancestors[index].Text = ""
		}
	}
	raw, err := value.Canonical(value.Map{"policy": i.Policy, "sources": selected, "host_ancestors": ancestors, "requirements": requirements})
	if err != nil {
		return nil, err
	}
	return value.Object(raw)
}

// Reference is the retained onboarding outcome: source/policy/manifest/scoped
// revision references and requirement observations, without rendered text or
// effective settings copies. Full expansion stays available via live inspection.
func (i SetupInventory) Reference() SetupInventory {
	i.Sources = append([]SetupSource{}, i.Sources...)
	for n := range i.Sources {
		i.Sources[n].Text = ""
	}
	i.Ancestors = append([]SetupSource{}, i.Ancestors...)
	for n := range i.Ancestors {
		i.Ancestors[n].Text = ""
	}
	i.Settings = nil
	i.DomainSettings = nil
	i.Recipes = append([]value.Map{}, i.Recipes...)
	for n, r := range i.Recipes {
		i.Recipes[n] = value.Merge(r, value.Map{})
		delete(i.Recipes[n], "text")
	}
	return i
}

func (i *SetupInventory) discoverGuidance(ctx context.Context, root string, full bool, work *SetupWork) error {
	names := map[string]bool{}
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		count++
		work.Entries++
		if count > 100000 {
			return errors.New("setup traversal exceeds 100000 entries")
		}
		if walkErr != nil {
			i.unresolved("discovery", path, walkErr.Error(), nil)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		rel = filepath.ToSlash(rel)
		if !utf8.ValidString(rel) {
			i.unresolved("discovery", root, "invalid UTF-8 source path", nil)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if sourceKind(rel) != "" {
			names[rel] = true
		}
		if full && strings.HasPrefix(rel, ".github/workflows/") && (strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml")) {
			work.ManifestReads++
			source := readSetupSource(root, rel, "validation", false)
			i.Recipes = append(i.Recipes, value.Map{"path": rel, "kind": "ci-workflow", "status": source.Status, "fingerprint": source.Fingerprint, "text": source.Text, "authority": "evidence only; no CI success or execution permission"})
			if source.Status != "inspected" {
				i.unresolved("validation-discovery", rel, source.Error, []string{ValidationSkill})
			}
		}
		if full {
			switch strings.ToLower(d.Name()) {
			case "go.mod", "go.work", "package.json", "pyproject.toml", "requirements.txt", "cargo.toml", ".tool-versions", ".nvmrc", "dockerfile", "makefile", "justfile":
				work.ManifestReads++
				source := readSetupSource(root, rel, "environment", false)
				i.Recipes = append(i.Recipes, value.Map{"path": rel, "kind": "discovered-manifest", "status": source.Status, "fingerprint": source.Fingerprint, "text": source.Text, "authority": "evidence only; no execution permission"})
				if source.Status != "inspected" {
					i.unresolved("validation-discovery", rel, source.Error, []string{ValidationSkill})
				}
				executable := ""
				switch strings.ToLower(d.Name()) {
				case "go.mod", "go.work":
					executable = "go"
				case "package.json":
					executable = "node"
				case "pyproject.toml", "requirements.txt":
					executable = "python3"
				case "cargo.toml":
					executable = "cargo"
				case "dockerfile":
					executable = "docker"
				case "makefile":
					executable = "make"
				case "justfile":
					executable = "just"
				}
				if executable != "" {
					r := SetupRequirement{Name: executable, Kind: "executable", Source: rel, Status: "unavailable"}
					if _, e := exec.LookPath(executable); e == nil {
						r.Status = "available"
					} else {
						r.Error = e.Error()
					}
					i.Environment = append(i.Environment, r)
				}
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		i.unresolved("discovery", root, err.Error(), nil)
	}
	include, exclude := map[string]bool{}, map[string]bool{}
	excludedTargets := map[string]bool{}
	for _, p := range i.Policy.Include {
		names[p] = true
		include[p] = true
	}
	for _, p := range i.Policy.Exclude {
		names[p] = true
		exclude[p] = true
		if target, e := filepath.EvalSymlinks(filepath.Join(root, p)); e == nil {
			excludedTargets[target] = true
		}
	}
	ordered := []string{}
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		kind := sourceKind(name)
		if kind == "" {
			kind = "custom"
		}
		selected := !exclude[name] && (include[name] || i.Policy.Mode == "all" || i.Policy.Mode == "human" && kind == "human")
		if target, e := filepath.EvalSymlinks(filepath.Join(root, name)); e == nil && excludedTargets[target] {
			selected = false
		}
		source := SetupSource{Path: name, Kind: kind, Selected: selected, Status: "unselected"}
		if full || selected {
			source = readSetupSource(root, name, kind, selected)
		}
		if source.Status != "inspected" && selected {
			i.unresolved("guidance", name, source.Error, nil)
		}
		i.Sources = append(i.Sources, source)
	}
	for parent, n := filepath.Dir(root), 0; parent != root && n < 256; n++ {
		path := filepath.Join(parent, "AGENTS.md")
		if _, e := os.Lstat(path); e == nil {
			source := readSetupSource(parent, "AGENTS.md", "host-ancestor", false)
			source.Path = path
			i.Ancestors = append(i.Ancestors, source)
			if source.Status != "inspected" {
				i.unresolved("ancestor-guidance", path, source.Error, nil)
			}
		}
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		parent = next
	}
	return nil
}

func guidanceRoot(ctx context.Context, directory string) (string, error) {
	root, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	// Repository-relative prerequisites and guidance share the actual Git root,
	// including requirements-only inspection without ambient source discovery.
	command := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--show-toplevel")
	if b, e := command.Output(); e == nil {
		root = strings.TrimSpace(string(b))
	}
	return root, ctx.Err()
}
