// Package servicepolicy restricts service work in addition to workflow authority.
// Policy files are supplied by the operator, never by a submitted job.
package servicepolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Policy struct {
	Improvements                        map[string]string     `json:",omitempty"`
	Delegations                         map[string]Delegation `json:",omitempty"`
	IssueRepairs                        *int                  `json:",omitempty"`
	Limits                              *Limits               `json:",omitempty"`
	Registry                            string                `json:",omitempty"`
	Scylla                              bool                  `json:",omitempty"`
	Image                               string                `json:",omitempty"`
	Profile                             string
	Intake                              map[string]bool
	Issues, IssueLabel                  string
	Permissions                         map[string]bool
	Merge, Method, Releases, Validation string
}

var pinnedImage = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(?::[0-9]+)?(?:/[a-z0-9][a-z0-9._-]*)+(?::[a-zA-Z0-9._-]+)?@sha256:[0-9a-f]{64}$`)

var intake = []string{"incoming_prs", "owned_prs", "propose_improvements", "initiate_improvements", "requested"}
var actions = []string{
	"release_preview",
	"repair_regressions",
	"generate_draft", "create_issues", "edit_issues", "edit_code", "push_commits", "create_prs", "edit_pr", "mark_ready",
	"respond_to_feedback", "resolve_threads", "dismiss_suggestions", "request_reviews", "post_review",
	"approve_prs", "approve_fork_ci", "rerun_ci", "repair_ci", "prepare_commits", "manage_backlog",
	"monitor_merges", "validate", "resolve_conflicts",
}

func preset(profile string) (Policy, error) {
	p := Policy{Profile: profile, Intake: map[string]bool{"requested": true}, Issues: "disabled", IssueLabel: "bot:implement", Permissions: map[string]bool{}, Merge: "disabled", Method: "repository_default", Releases: "disabled", Validation: "isolated_and_ci"}
	switch profile {
	case "autonomous":
		p.Intake["initiate_improvements"] = true
		p.Permissions["manage_backlog"] = true
		fallthrough
	case "developer":
		p.Issues = "labeled"
		p.Merge = "owner_approval"
		p.Releases = "prepare"
		for _, key := range []string{"incoming_prs", "owned_prs", "propose_improvements"} {
			p.Intake[key] = true
		}
		for _, key := range []string{"generate_draft", "create_issues", "edit_issues", "edit_pr", "mark_ready", "respond_to_feedback", "resolve_threads", "request_reviews", "post_review", "rerun_ci", "repair_ci", "resolve_conflicts", "monitor_merges"} {
			p.Permissions[key] = true
		}
		fallthrough
	case "assisted":
		for _, key := range []string{"edit_code", "push_commits", "create_prs", "prepare_commits", "validate"} {
			p.Permissions[key] = true
		}
	case "observe":
		p.Intake["incoming_prs"], p.Intake["owned_prs"] = true, true
	default:
		return Policy{}, errors.New("unknown service profile")
	}
	return p, nil
}

// Only objects and scalar fields are supported. Reject duplicate decoded keys,
// including escaped equivalents, before interpreting overrides.
func object(d *json.Decoder, depth int) (value.Map, error) {
	if depth > 5 {
		return nil, errors.New("service policy too deep")
	}
	m := value.Map{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		k, ok := key.(string)
		if !ok || k == "" {
			return nil, errors.New("invalid policy key")
		}
		if _, exists := m[k]; exists {
			return nil, errors.New("duplicate policy key")
		}
		v, err := d.Token()
		if err != nil {
			return nil, err
		}
		if v == json.Delim('{') {
			v, err = object(d, depth+1)
			if err != nil {
				return nil, err
			}
		} else if v == nil || v == json.Delim('[') {
			return nil, errors.New("invalid policy field")
		}
		m[k] = v
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("invalid service policy object")
	}
	return m, nil
}

func parse(raw []byte) (value.Map, error) {
	if err := jsonunicode.Validate(raw); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if first, e := d.Token(); e != nil || first != json.Delim('{') {
		return nil, errors.New("service policy must be an object")
	}
	doc, err := object(d, 0)
	if err != nil {
		return nil, err
	}
	repos := value.Obj(doc["repositories"])
	if _, ok := doc["limits"]; ok {
		if len(doc) != 3 {
			return nil, errors.New("unexpected service policy field")
		}
	} else if len(doc) != 2 {
		return nil, errors.New("unexpected service policy field")
	}
	if doc["version"] != json.Number("1") || len(repos) == 0 {
		return nil, errors.New("expected version 1 and repository policies")
	}
	return doc, nil
}

func decode(row value.Map) (Policy, error) {
	p, err := preset(value.String(row["profile"]))
	if err != nil {
		return Policy{}, err
	}
	for group, v := range row {
		if group == "profile" {
			continue
		}
		opts := value.Obj(v)
		if group == "improvements" && len(opts) > 0 {
			p.Improvements = map[string]string{}
			for topic, raw := range opts {
				if !slices.Contains([]string{"api", "routing", "discovery", "balancing", "connections", "retries", "errors", "authentication", "compression", "configuration", "compatibility"}, topic) || raw != "issue" && raw != "implement" {
					return Policy{}, errors.New("invalid improvement topic or mode")
				}
				p.Improvements[topic] = value.String(raw)
			}
			continue
		}
		if group == "delegations" && len(opts) > 0 {
			p.Delegations, err = delegations(opts)
			if err != nil {
				return Policy{}, err
			}
			continue
		}
		if opts == nil || !slices.Contains([]string{"intake", "permissions", "merge", "releases", "validation"}, group) {
			return Policy{}, fmt.Errorf("invalid service policy group %q", group)
		}
		for k, v := range opts {
			text, _ := v.(string)
			flag, boolean := v.(bool)
			switch {
			case group == "validation" && k == "issue_repairs":
				n := value.Int(v)
				if n < 0 || n > 5 || v != json.Number(fmt.Sprint(n)) {
					return Policy{}, errors.New("issue_repairs must be an integer from zero to five")
				}
				p.IssueRepairs = &n
			case group == "intake" && slices.Contains(intake, k) && boolean:
				p.Intake[k] = flag
			case group == "permissions" && slices.Contains(actions, k) && boolean:
				p.Permissions[k] = flag
			case group == "intake" && k == "issues" && slices.Contains([]string{"disabled", "labeled", "all"}, text):
				p.Issues = text
			case group == "intake" && k == "issue_label" && strings.TrimSpace(text) != "" && text == strings.TrimSpace(text):
				p.IssueLabel = text
			case group == "merge" && k == "mode" && slices.Contains([]string{"disabled", "explicit", "owner_approval", "repository_rules"}, text):
				p.Merge = text
			case group == "merge" && k == "method" && slices.Contains([]string{"repository_default", "merge", "rebase", "squash"}, text):
				p.Method = text
			case group == "releases" && k == "mode" && slices.Contains([]string{"disabled", "prepare", "explicit", "automatic"}, text):
				p.Releases = text
			case group == "validation" && k == "scylla" && boolean:
				p.Scylla = flag
			case group == "validation" && k == "cache_registry" && slices.Contains([]string{"proxy.golang.org", "repo.maven.apache.org", "registry.npmjs.org", "pypi.org", "crates.io", "api.nuget.org", "center2.conan.io"}, text):
				p.Registry = text
			case group == "validation" && k == "image" && len(text) <= 512 && pinnedImage.MatchString(text):
				p.Image = text
			case group == "validation" && k == "mode" && text == "ci_only":
				p.Validation = "ci"
			case group == "validation" && k == "mode" && slices.Contains([]string{"isolated", "isolated_and_ci", "ci"}, text):
				p.Validation = text
			default:
				return Policy{}, fmt.Errorf("invalid service setting %s.%s", group, k)
			}
		}
	}
	return p, nil
}

var name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]+$`)

func valid(repo string) bool {
	_, base, _ := strings.Cut(repo, "/")
	return name.MatchString(repo) && base != "." && base != ".." && !strings.HasSuffix(base, ".git")
}

func resolve(raw []byte, repo string) (Policy, error) {
	key, ok := strings.CutPrefix(repo, "github.com/")
	if !ok || !valid(key) {
		return Policy{}, errors.New("canonical github.com/owner/repository required")
	}
	return selectPolicy(raw, key)
}
func selectPolicy(raw []byte, key string) (Policy, error) {
	doc, err := parse(raw)
	if err != nil {
		return Policy{}, err
	}
	repos := value.Obj(doc["repositories"])
	var global Limits
	_, hasGlobal := doc["limits"]
	if hasGlobal {
		if err = global.parse(value.Obj(doc["limits"]), true); err != nil {
			return Policy{}, err
		}
	}
	var selected Policy
	best := -1
	for pattern, entry := range repos {
		prefix, wild := strings.CutSuffix(pattern, "*")
		if !valid(prefix) {
			return Policy{}, errors.New("invalid operator repository selector")
		}
		row := value.Obj(entry)
		limits := global
		_, hasLocal := row["limits"]
		if hasLocal {
			if err = limits.parse(value.Obj(row["limits"]), false); err != nil {
				return Policy{}, err
			}
			delete(row, "limits")
		}
		p, err := decode(row)
		if wild && len(p.Improvements) > 0 {
			return Policy{}, errors.New("automatic improvements require exact repository")
		}
		if wild && len(p.Delegations) > 0 {
			return Policy{}, errors.New("PR delegation requires exact repository")
		}
		if hasGlobal || hasLocal {
			p.Limits = &limits
		}
		if err != nil {
			return Policy{}, fmt.Errorf("%s: %w", pattern, err)
		}
		if !wild && key == prefix {
			selected = p
			best = len(key) + 1
		}
		if wild && strings.HasPrefix(key, prefix) && len(prefix) > best {
			selected = p
			best = len(prefix)
		}
	}
	if best < 0 && key != "" {
		return Policy{}, errors.New("repository is not enrolled")
	}
	return selected, nil
}

type Source struct{ Path string }

func (s Source) Validate() error {
	raw, err := s.read()
	if err != nil {
		return err
	}
	_, err = selectPolicy(raw, "")
	return err
}
func (s Source) Load(repo string) (Policy, error) {
	raw, err := s.read()
	if err != nil {
		return Policy{}, err
	}
	return resolve(raw, repo)
}
func (s Source) read() ([]byte, error) {
	if !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path {
		return nil, errors.New("absolute operator policy path required")
	}
	parent := filepath.Dir(s.Path)
	if real, err := filepath.EvalSymlinks(parent); err != nil || real != parent {
		return nil, errors.New("operator policy directory must be canonical")
	}
	raw, mode, err := storage.ReadRegular(s.Path, 1<<20)
	if err != nil {
		return nil, err
	}
	if mode&0022 != 0 {
		return nil, errors.New("operator policy must not be group or world writable")
	}
	return raw, nil
}

// Gate is reconstituted from a trusted queue record. Any effective change
// requires fresh admission, so a later grant cannot expand an existing job.
type Gate struct {
	regressionCheck func(context.Context) error
	regression      string
	pull            Pull
	sourceHash      string
	controls        Controls
	installation    Installation
	source          Source
	repo, digest    string
	event           string
	labels          []string
}

func (s Source) Admit(repo, checkout string) (Gate, error) {
	if checkout != "" {
		if err := storage.OutsideCheckout(s.Path, checkout); err != nil {
			return Gate{}, err
		}
	}
	p, err := s.Load(repo)
	if err != nil {
		return Gate{}, err
	}
	return Gate{source: s, repo: repo, digest: identity(repo, p), event: "requested"}, nil
}
func identity(repo string, p Policy) string {
	return value.MustDigest(value.Map{"version": 1, "repository": repo, "policy": p})
}
func (g Gate) Digest() string {
	if g.sourceHash != "" {
		hash := g.sourceHash
		g.sourceHash = ""
		return value.MustDigest([]string{g.Digest(), g.event, hash})
	}
	if g.installation == nil {
		return g.digest
	}
	return value.MustDigest([]string{g.digest, g.installation.IdentityDigest()})
}
func (g Gate) Current() (Policy, error) {
	p, err := g.source.Load(g.repo)
	if err != nil {
		return Policy{}, err
	}
	if identity(g.repo, p) != g.digest {
		return Policy{}, errors.New("service policy changed, fresh admission required")
	}
	return p, nil
}

// Intake uses only the event kind and labels verified by the controller.
func (g Gate) Intake(kind string, labels []string) error {
	p, err := g.Current()
	if err != nil {
		return err
	}
	if p.Intake[kind] || kind == "issue" && (p.Issues == "all" || p.Issues == "labeled" && slices.Contains(labels, p.IssueLabel)) {
		return nil
	}
	return errors.New("service intake denied")
}

// ForEvent binds controller-verified intake to a service manager. Untrusted
// request fields cannot select an event, label, or repository.
func (g Gate) ForEvent(kind string, labels []string) (Gate, error) {
	if err := g.Intake(kind, labels); err != nil {
		return Gate{}, err
	}
	g.event = kind
	g.labels = slices.Clone(labels)
	return g, nil
}
func (g Gate) CheckIntake() error {
	if g.regression != "" {
		p, err := g.Current()
		if err != nil {
			return err
		}
		for _, key := range []string{"monitor_merges", "repair_regressions", "edit_code", "validate", "prepare_commits", "generate_draft", "push_commits", "create_prs"} {
			if !p.Permissions[key] {
				return errors.New("regression permission missing: " + key)
			}
		}
		return nil
	}
	return g.Intake(g.event, g.labels)
}
func (g Gate) ForRegression(target, source string) (Gate, error) {
	if !pullSHA.MatchString(target) || source == "" {
		return Gate{}, errors.New("invalid regression target")
	}
	g.regression, g.sourceHash, g.event = target, source, "regression"
	return g, g.CheckIntake()
}
func (g Gate) Regression() string { return g.regression }

type gateKey struct{}

func (g Gate) Bind(ctx context.Context) context.Context { return context.WithValue(ctx, gateKey{}, g) }
func Bound(ctx context.Context) (Gate, bool)            { g, ok := ctx.Value(gateKey{}).(Gate); return g, ok }

// Check never grants workflow authority. Interactive callers without a service
// binding retain their existing checks.
func Check(ctx context.Context, repo string, permissions ...string) error {
	g, ok := Bound(ctx)
	if !ok {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if repo != g.repo {
		return errors.New("service policy repository mismatch")
	}
	p, err := g.Current()
	if err != nil {
		return err
	}
	for _, key := range permissions {
		if g.Incoming() && key != "validate" && key != "post_review" && key != "approve_prs" && key != "approve_fork_ci" && key != "respond_to_feedback" {
			return errors.New("incoming PR branch is read-only")
		}
		if !p.Permissions[key] {
			return fmt.Errorf("service policy denies %s", key)
		}
	}
	return nil
}

// Repository identifies the operator-selected target for typed adapters.
func (g Gate) Repository() string { return g.repo }

func (g Gate) WithRegressionCheck(check func(context.Context) error) Gate {
	g.regressionCheck = check
	return g
}
