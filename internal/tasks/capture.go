// Package tasks implements compatible identities, input capture and retained work.
package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Contract = 2

var repoPattern = regexp.MustCompile(`^[a-z0-9.-]+/[a-z0-9_.-]+/[a-z0-9_.-]+$`)

// RepositoryIdentity adds repository subjects without changing historical PR
// identities, keys or manifest paths.
func RepositoryIdentity(repository string) (value.Map, error) {
	repository = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(repository), "remote:"), ".git")
	if !repoPattern.MatchString(repository) {
		return nil, errors.New("repository must be HOST/OWNER/REPO")
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "." || part == ".." {
			return nil, errors.New("repository identity cannot contain traversal")
		}
	}
	return value.Map{"repository": repository, "subject_kind": "repository"}, nil
}

func Identity(repository, pr string) (value.Map, error) {
	repository = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(repository), "remote:"), ".git")
	if !repoPattern.MatchString(repository) {
		return nil, errors.New("repository must be HOST/OWNER/REPO")
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "." || part == ".." {
			return nil, errors.New("repository identity cannot contain path traversal components")
		}
	}
	u, e := url.Parse(pr)
	if e != nil {
		return nil, e
	}
	parts := strings.Split(strings.TrimRight(u.Path, "/"), "/")
	if u.Scheme != "https" || u.RawPath != "" || u.ForceQuery || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(parts) != 5 || parts[3] != "pull" || strings.ToLower(u.Host+"/"+parts[1]+"/"+parts[2]) != repository {
		return nil, errors.New("PR URL must identify the canonical repository")
	}
	if strings.Trim(parts[4], "0123456789") != "" {
		return nil, errors.New("decimal PR number required")
	}
	n, e := strconv.Atoi(parts[4])
	if e != nil || n <= 0 {
		return nil, errors.New("positive PR number required")
	}
	return value.Map{"repository": repository, "pr": fmt.Sprintf("https://%s/pull/%d", repository, n)}, nil
}
func Key(subject value.Map, task, skill string, options value.Map) string {
	const assessment = "dk-workflows:dk-pr-assessment"
	if task == "pr-purpose-assessment" && (skill == assessment || skill == "dk-workflows:dk-issue-alternatives" || skill == "dk-workflows:dk-pr-alternatives" || skill == "dk-workflows:dk-issue-implementation-alternatives") {
		skill = assessment
	} else if value.Obj(options["alternatives"])["owner"] == "dk-workflows:dk-pr-fix" {
		skill = "dk-workflows:dk-pr-fix"
	} else {
		stages := map[string]bool{"assessment": true, "comparison": true, "impact": true, "selection": true, "alignment": true, "verification": true}
		stage := value.String(value.Obj(options["alternatives"])["stage"])
		compatible := skill == "dk-workflows:dk-pr-review" || aliasesSkill(skill) || stages[stage]
		if candidate := strings.TrimSuffix(strings.TrimPrefix(task, "alternatives-"), "-review"); compatible && stages[candidate] && task == "alternatives-"+candidate+"-review" {
			task = "architecture-" + strings.TrimPrefix(task, "alternatives-")
		}
		for newName, old := range map[string]string{"dk-workflows:dk-alternatives-review": "dk-workflows:dk-architecture-review", "dk-workflows:dk-pr-review-alternatives": "dk-workflows:dk-pr-review-architect", "dk-workflows:dk-issue-alternatives": "dk-workflows:dk-issue-implementation-alternatives"} {
			if skill == newName {
				skill = old
			}
		}
	}
	return value.MustDigest(value.Merge(subject, value.Map{"task": task, "skill": skill}))
}
func aliasesSkill(skill string) bool {
	for _, pair := range [][2]string{{"dk-workflows:dk-architecture-review", "dk-workflows:dk-alternatives-review"}, {"dk-workflows:dk-pr-review-architect", "dk-workflows:dk-pr-review-alternatives"}, {"dk-workflows:dk-issue-implementation-alternatives", "dk-workflows:dk-issue-alternatives"}} {
		if pair[0] == skill || pair[1] == skill {
			return true
		}
	}
	return false
}

const resourceNodeLimit = 100000
const resourceDepthLimit = 256

// Resource preserves the historical capture format for admitted resources.
func Resource(path string) (value.Map, error) { return ResourceContext(context.Background(), path) }

// ResourceCapturer shares a traversal budget across one command's resources.
// It is used serially and discarded after the command.
type ResourceCapturer struct {
	ctx           context.Context
	remaining     int
	includeCaches bool
	excluded      map[string]bool
}

func NewResourceCapturer(ctx context.Context) *ResourceCapturer {
	return &ResourceCapturer{ctx: ctx, remaining: resourceNodeLimit}
}
func (c *ResourceCapturer) Capture(path string) (value.Map, error) {
	return resourcePolicy(c.ctx, path, map[string]bool{}, &c.remaining, c.includeCaches, c.excluded)
}

func NewContinuationResourceCapturer(ctx context.Context) *ResourceCapturer {
	return &ResourceCapturer{ctx: ctx, remaining: resourceNodeLimit, includeCaches: true}
}
func ResourceContext(ctx context.Context, path string) (value.Map, error) {
	return NewResourceCapturer(ctx).Capture(path)
}

// IsMissingResourceRoot distinguishes an observed absent selection from a
// traversal failure inside an existing entry, including dangling symlinks.
// Resource observations are not an atomic filesystem snapshot.
func IsMissingResourceRoot(path string, captureErr error) bool {
	if !errors.Is(captureErr, os.ErrNotExist) {
		return false
	}
	_, rootErr := os.Lstat(path)
	return errors.Is(rootErr, os.ErrNotExist)
}

func resource(ctx context.Context, path string, ancestors map[string]bool, remaining *int) (value.Map, error) {
	return resourcePolicy(ctx, path, ancestors, remaining, false, nil)
}
func resourcePolicy(ctx context.Context, path string, ancestors map[string]bool, remaining *int, includeCaches bool, excluded map[string]bool) (value.Map, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !utf8.ValidString(path) {
		return nil, errors.New("resource path must be valid UTF-8")
	}
	if *remaining <= 0 || len(ancestors) >= resourceDepthLimit {
		return nil, errors.New("resource traversal limit exceeded")
	}
	*remaining--
	abs, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	resolved, e := filepath.EvalSymlinks(abs)
	if e != nil {
		return nil, e
	}
	if !utf8.ValidString(resolved) {
		return nil, errors.New("resolved resource path must be valid UTF-8")
	}
	if excluded[abs] || excluded[resolved] {
		return nil, errors.New("excluded repository instruction in task resources")
	}
	if ancestors[resolved] {
		return nil, errors.New("cyclic resource symlink")
	}
	info, e := os.Stat(abs)
	if e != nil {
		return nil, e
	}
	own, e := os.Lstat(abs)
	if e != nil {
		return nil, e
	}
	var link any
	if own.Mode()&os.ModeSymlink != 0 {
		link = resolved
	}
	if info.IsDir() {
		dir, e := os.Open(abs)
		if e != nil {
			return nil, e
		}
		entries, e := dir.ReadDir(*remaining + 1)
		closeErr := dir.Close()
		if e != nil && !errors.Is(e, io.EOF) {
			return nil, e
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(entries) > *remaining {
			return nil, errors.New("resource traversal limit exceeded")
		}
		children := value.Map{}
		ancestors[resolved] = true
		defer delete(ancestors, resolved)
		for _, entry := range entries {
			if entry.Name() == ".git" || !includeCaches && (entry.Name() == "__pycache__" || entry.Name() == ".pytest_cache") {
				continue
			}
			v, e := resourcePolicy(ctx, filepath.Join(abs, entry.Name()), ancestors, remaining, includeCaches, excluded)
			if e != nil {
				return nil, e
			}
			children[entry.Name()] = v
		}
		return value.Map{"kind": "directory", "link": link, "children": children}, nil
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("resource must be a regular file")
	}
	b, e := os.ReadFile(abs)
	if e != nil {
		return nil, e
	}
	return value.Map{"kind": "file", "sha256": value.Hash(b), "executable": info.Mode()&0111 != 0, "link": link}, nil
}
func Git(ctx context.Context, checkout string, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("Git capture operation required")
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", checkout}, args...)...)
	if err := installationRead(ctx, &cmd.Env, checkout, args); err != nil {
		return nil, err
	}
	b, e := cmd.Output()
	if e != nil {
		return nil, fmt.Errorf("Git capture failed for %s: %w", args[0], e)
	}
	return b, nil
}

var captureOID = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")

// Batch only complete object names. Git may silently omit unresolved
// arguments with --revs-only, so require exactly one ID per input.
// Never cache a result across captures, including for immutable pins.
func resolveCapturePins(ctx context.Context, checkout string, source value.Map, kind string) (value.Map, error) {
	keys := [...]string{"target", "base", "head"}
	immutable := true
	args := []string{"rev-parse", "--revs-only", "--end-of-options"}
	for _, key := range keys {
		ref := value.String(source[key])
		if !value.Text(ref) {
			return nil, errors.New("Git pins must be nonempty")
		}
		immutable = immutable && captureOID.MatchString(ref)
		args = append(args, ref+"^{"+kind+"}")
	}
	result := value.Map{}
	if immutable {
		raw, err := Git(ctx, checkout, args...)
		if err != nil {
			return nil, err
		}
		ids := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		if len(ids) != len(keys) {
			return nil, fmt.Errorf("Git did not resolve all %s pins", kind)
		}
		for i, key := range keys {
			result[key] = ids[i]
		}
	} else {
		resolved := map[string]string{}
		for _, key := range keys {
			ref := value.String(source[key])
			if _, ok := resolved[ref]; !ok {
				raw, err := Git(ctx, checkout, "rev-parse", "--verify", "--end-of-options", ref+"^{"+kind+"}")
				if err != nil {
					return nil, err
				}
				resolved[ref] = strings.TrimSuffix(string(raw), "\n")
			}
			result[key] = resolved[ref]
		}
	}
	for _, key := range keys {
		if !captureOID.MatchString(value.String(result[key])) {
			return nil, fmt.Errorf("invalid Git %s for %s", kind, key)
		}
	}
	return result, nil
}

func captureGit(ctx context.Context, source value.Map) (value.Map, value.Map, error) {
	checkout := value.String(source["checkout"])
	commits, e := resolveCapturePins(ctx, checkout, source, "commit")
	if e != nil {
		return nil, nil, e
	}
	trees, e := resolveCapturePins(ctx, checkout, commits, "tree")
	if e != nil {
		return nil, nil, e
	}
	diff, e := Git(ctx, checkout, "-c", "diff.renames=false", "diff", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "--no-relative", "--no-renames", value.String(commits["base"]), value.String(commits["head"]), "--")
	if e != nil {
		return nil, nil, e
	}
	inputs := value.Map{"trees": trees, "diff_sha256": value.Hash(diff)}
	if value.Bool(source["history"]) {
		b, e := Git(ctx, checkout, "log", "--format=raw", "--no-abbrev", "--no-decorate", "--no-notes", value.String(commits["target"])+".."+value.String(commits["head"]))
		if e != nil {
			return nil, nil, e
		}
		inputs["history"] = value.Hash(b)
	}
	if value.Bool(source["head_sensitive"]) {
		inputs["commits"] = commits
	}
	abs, e := filepath.EvalSymlinks(checkout)
	if e != nil {
		return nil, nil, e
	}
	abs, e = filepath.Abs(abs)
	return inputs, value.Map{"checkout": abs, "commits": commits}, e
}

type Capture struct {
	assessed     *preparedTask
	Key          string
	Fingerprint  string
	Components   value.Map
	Provenance   value.Map
	Subject      value.Map
	Cacheable    bool
	HookPhase    value.Map `json:"HookPhase,omitempty"`
	TaskContract value.Map `json:"TaskContract,omitempty"`
	Checklist    value.Map // Completion contract; excluded from the primary fingerprint.
}

func CaptureSpec(ctx context.Context, spec value.Map) (Capture, error) {
	var c Capture
	subject, e := specSubject(spec)
	if e != nil {
		return c, e
	}
	task := value.Obj(spec["task"])
	skill := value.Obj(spec["skill"])
	if !value.Text(task["id"]) || !value.Text(task["instructions"]) {
		return c, errors.New("task id and instructions required")
	}
	if e = config.ValidateSkill(value.String(skill["identity"])); e != nil {
		return c, e
	}
	options := value.Obj(spec["options"])
	if options == nil {
		return c, errors.New("options object required")
	}
	if complete, ok := spec["governing_inputs_complete"]; ok {
		if _, valid := complete.(bool); !valid {
			return c, errors.New("governing inputs flag must be boolean")
		}
	}
	if raw, ok := spec["git"]; ok {
		git := value.Obj(raw)
		for _, key := range []string{"checkout", "target", "base", "head"} {
			if !value.Text(git[key]) {
				return c, fmt.Errorf("nonempty Git %s required", key)
			}
		}
		for _, key := range []string{"history", "head_sensitive"} {
			if raw, ok := git[key]; ok {
				if _, valid := raw.(bool); !valid {
					return c, fmt.Errorf("Git %s must be boolean", key)
				}
			}
		}
	}
	if raw, ok := spec["native_review"]; ok {
		if err := NativeContract(value.Obj(raw)); err != nil {
			return c, err
		}
	}
	cacheable := true
	if v, ok := spec["cacheable"]; ok {
		var valid bool
		cacheable, valid = v.(bool)
		if !valid {
			return c, errors.New("cacheable must be boolean")
		}
	}
	if cacheable && (len(value.Obj(skill["resources"])) == 0 || spec["governing_inputs_complete"] != true) {
		return c, errors.New("cache requires captured resources and complete governing inputs")
	}
	capturer := NewResourceCapturer(ctx)
	capturer.excluded, e = validateTaskPolicy(ctx, spec, value.String(subject["repository"]))
	if e != nil {
		return c, e
	}
	files := func(raw any) (value.Map, error) {
		m := value.Obj(raw)
		if m == nil {
			return nil, errors.New("resource map required")
		}
		r := value.Map{}
		for k, v := range m {
			p, ok := v.(string)
			if !ok || p == "" {
				return nil, errors.New("resource path must be a nonempty string")
			}
			if !utf8.ValidString(k) {
				return nil, errors.New("resource name must be valid UTF-8")
			}
			capture, e := capturer.Capture(p)
			if e != nil {
				return nil, e
			}
			r[k] = capture
		}
		return r, nil
	}
	resources, e := files(skill["resources"])
	if e != nil {
		return c, e
	}
	instructions, e := files(spec["instructions"])
	if e != nil {
		return c, e
	}
	inputs, e := files(spec["inputs"])
	if e != nil {
		return c, e
	}
	// Embedded files augment the existing resource set only after checking
	// the caller's own resource and completeness requirements.
	for label, digest := range value.Obj(spec["behavior_assets"]) {
		for {
			if _, taken := resources[label]; !taken {
				break
			}
			label += "_"
		}
		resources[label] = value.Map{"kind": "file", "sha256": digest, "executable": false, "link": nil}
	}
	provenance := value.Map{}
	if source := value.Obj(spec["git"]); source != nil {
		captured, p, e := captureGit(ctx, source)
		if e != nil {
			return c, e
		}
		if previous, ok := inputs["git"]; ok {
			captured["resource"] = previous
		}
		inputs["git"] = captured
		provenance = p
	}
	options = value.Clone(options).(value.Map)
	if _, err := processLimits(options["process_limits"]); err != nil {
		return c, err
	}
	phase := value.Obj(options["hook_phase"])
	if options["hook_phase"] != nil || options["cycle_hook"] != nil {
		if _, err := hookKey(phase); err != nil {
			return c, err
		}
	}
	delete(options, "hook_phase")
	components := value.Merge(subject, value.Map{"contract": Contract, "task": task, "skill": value.Map{"identity": skill["identity"], "resources": resources}, "instructions": instructions, "inputs": inputs, "options": options})
	if policy := value.Obj(spec["instruction_policy"]); policy != nil {
		components["instruction_policy"] = policy["fingerprint"]
	}
	if review, ok := spec["native_review"]; ok {
		components["native_review"] = review
	}
	if review := value.Obj(spec["go_external_review"]); review != nil {
		components["go_external_review"] = review
	}
	c = Capture{HookPhase: phase, Key: Key(subject, value.String(task["id"]), value.String(skill["identity"]), options), Fingerprint: value.MustDigest(components), Components: components, Provenance: provenance, Subject: subject, Cacheable: cacheable}
	_, custom := spec["checklist"]
	_, required := spec["required"]
	if custom || required {
		if _, managed := spec["go_checklist"]; managed {
			return Capture{}, errors.New("cannot mix managed and task checklist contracts")
		}
		c.TaskContract, e = TaskChecklist(components, spec)
		if e != nil {
			return Capture{}, e
		}
	}
	if raw, ok := spec["go_checklist"]; ok {
		c.Checklist = value.Obj(raw)
		if err := ValidateChecklistContract(c.Checklist); err != nil {
			return Capture{}, err
		}
	}
	return c, nil
}

// ContinuationResourceContext includes cache directories readable by semantic
// tools. Legacy Resource/CaptureSpec hashes retain their historical exclusions.
func ContinuationResourceContext(ctx context.Context, path string) (value.Map, error) {
	remaining := resourceNodeLimit
	return resourcePolicy(ctx, path, map[string]bool{}, &remaining, true, nil)
}

func specSubject(spec value.Map) (value.Map, error) {
	if spec["subject_kind"] == "repository" {
		if value.String(spec["pr"]) != "" {
			return nil, errors.New("repository subject cannot carry a PR")
		}
		return RepositoryIdentity(value.String(spec["repository"]))
	}
	return Identity(value.String(spec["repository"]), value.String(spec["pr"]))
}
