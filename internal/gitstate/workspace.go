package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Workspace is a controller capability, never a model tool. Its private ledger
// records exact accepted bytes/index entries, not a blanket claim on a directory.
type Workspace struct {
	root, source, identity, id string
	locations                  storage.Locations
}
type WorkspaceInfo struct {
	Directory     string   `json:"directory"`
	Branch        string   `json:"branch"`
	Base          string   `json:"base"`
	SourceChanges []string `json:"source_changes"`
	Owned         []string `json:"owned"`
}
type FileState struct {
	Index      []string `json:"index"`
	Kind       string   `json:"kind"`
	Hash       string   `json:"hash"`
	Executable bool     `json:"executable"`
	// Mode is pinned by source-effect receipts. Its absence retains legacy
	// snapshot identities, which recorded only Git's owner-execute semantics.
	Mode *uint32 `json:"mode,omitempty"`
}
type WorkspaceSnapshot struct {
	Head  string               `json:"head"`
	Ref   string               `json:"ref"`
	Files map[string]FileState `json:"files"`
	// Staged retains Git's effective cached diff, including intent-to-add semantics
	// that ls-files' mode/object/stage/tag listing does not expose.
	Staged map[string]string `json:"staged"`
}
type workspaceRecord struct {
	Schema            int                `json:"schema"`
	ID                string             `json:"id"`
	Identity          string             `json:"identity"`
	Source            string             `json:"source"`
	Common            string             `json:"common"`
	CommonIdentity    string             `json:"common_identity"`
	WorktreeIdentity  string             `json:"worktree_identity,omitempty"`
	GitDirectory      string             `json:"git_directory,omitempty"`
	Recreating        bool               `json:"recreating,omitempty"`
	Directory         string             `json:"directory"`
	Branch            string             `json:"branch"`
	Base              string             `json:"base"`
	SourceFingerprint string             `json:"source_fingerprint"`
	SourceChanges     []string           `json:"source_changes"`
	State             string             `json:"state"`
	Expected          *WorkspaceSnapshot `json:"expected,omitempty"`
	Owned             []string           `json:"owned"`
	Initial           string             `json:"initial,omitempty"`
	Receipt           string             `json:"receipt,omitempty"`
	Foreign           string             `json:"foreign,omitempty"`
	ForeignPending    bool               `json:"foreign_pending,omitempty"`
	Integration       string             `json:"integration,omitempty"`
	Commit            string             `json:"commit_preparation,omitempty"`
	RetiredCommits    []string           `json:"retired_commit_preparations,omitempty"`
	SeriesBase        string             `json:"series_base,omitempty"`
}

const workspaceSchema = 2

var workspaceID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var workspaceDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func OpenWorkspace(loc storage.Locations, id, source, identity string) (*Workspace, error) {
	if err := workspaceEnvironment(); err != nil {
		return nil, err
	}
	if !workspaceID.MatchString(id) || !workspaceDigest.MatchString(identity) || !filepath.IsAbs(source) {
		return nil, errors.New("invalid workspace assignment")
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		return nil, err
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	root, err = storage.ResolveExisting(filepath.Join(root, "managed-workspaces", id))
	if err != nil {
		return nil, err
	}
	if err = storage.Outside(root, source); err != nil {
		return nil, err
	}
	for p := root; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			return nil, errors.New("workspace ledger must remain outside repositories")
		}
	}
	return &Workspace{root: root, source: source, identity: identity, id: id, locations: loc}, nil
}
func workspaceGit(ctx context.Context, directory string, args ...string) ([]byte, error) {
	if err := workspaceEnvironment(); err != nil {
		return nil, err
	}
	return physicalGit(ctx, directory, append([]string{"--no-optional-locks"}, args...)...)
}
func canonicalGitPath(ctx context.Context, dir, arg string) (string, error) {
	b, err := workspaceGit(ctx, dir, "rev-parse", "--path-format=absolute", arg)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(b), "\n"))
}

// PrepareWorkspace persists intent before any Git mutation. Only fresh request
// acceptance calls this; recovery never synthesizes a missing ledger.
func PrepareWorkspace(ctx context.Context, loc storage.Locations, id, source, identity string) (*Workspace, error) {
	w, err := OpenWorkspace(loc, id, source, identity)
	if err != nil {
		return nil, err
	}
	source = w.source
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(w.root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() != ".lock" {
			return nil, errors.New("workspace already has retained history")
		}
	}
	top, err := canonicalGitPath(ctx, source, "--show-toplevel")
	if err != nil {
		return nil, err
	}
	if top != source {
		return nil, errors.New("workspace source must be the physical checkout root")
	}
	common, err := canonicalGitPath(ctx, source, "--git-common-dir")
	if err != nil {
		return nil, err
	}
	commonIdentity, err := storage.DirectoryIdentity(common)
	if err != nil {
		return nil, err
	}
	snap, err := InspectWorkspace(ctx, source)
	if err != nil {
		return nil, err
	}
	changes, err := sourceChanges(ctx, source)
	if err != nil {
		return nil, err
	}
	r := workspaceRecord{Schema: workspaceSchema, ID: id, Identity: identity, Source: source, Common: common, CommonIdentity: commonIdentity, Directory: filepath.Join(w.root, "checkout"), Branch: "refs/heads/dk-workflows/" + id, Base: snap.Head, SourceFingerprint: value.MustDigest(snap), SeriesBase: snap.Head, SourceChanges: changes, State: "prepared", Owned: []string{}}
	if gate, ok := servicepolicy.Bound(ctx); ok && (gate.Pull().Number > 0 || gate.Regression() != "") {
		pin := gate.Pull()
		if tip := gate.Regression(); tip != "" {
			pin.Head, pin.Base, pin.Target = tip, tip, tip
		}
		for _, sha := range []string{pin.Head, pin.Target, pin.Base} {
			if got, e := Resolve(ctx, source, sha, "commit"); e == nil && got == sha {
				continue
			}
			if _, err = tasks.Git(ctx, source, "--no-replace-objects", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "https://"+gate.Repository()+".git", sha); err != nil {
				return nil, err
			}
			if got, e := Resolve(ctx, source, sha, "commit"); e != nil || got != sha {
				return nil, errors.New("pinned PR commit unavailable")
			}
		}
		r.Base, r.SeriesBase = pin.Head, pin.Head
	}
	if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
		return nil, err
	}
	return w, nil
}
func sourceChanges(ctx context.Context, dir string) ([]string, error) {
	raw, err := workspaceGit(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return nil, err
	}
	// Retain names only; the original checkout's content is never imported.
	names := []string{}
	parts := bytes.Split(raw, []byte{0})
	for i := 0; i < len(parts)-1; i++ {
		p := parts[i]
		if len(p) < 4 || !utf8.Valid(p) {
			return nil, errors.New("invalid Git status path")
		}
		names = append(names, string(p[3:]))
		if p[0] == 'R' || p[0] == 'C' || p[1] == 'R' || p[1] == 'C' {
			i++
			if i >= len(parts)-1 {
				return nil, errors.New("truncated Git rename")
			}
			if len(parts[i]) == 0 || !utf8.Valid(parts[i]) {
				return nil, errors.New("invalid Git rename source path")
			}
			names = append(names, string(parts[i]))
		}
	}
	sort.Strings(names)
	return names, nil
}
func (w *Workspace) load() (workspaceRecord, error) {
	var r workspaceRecord
	b, err := os.ReadFile(filepath.Join(w.root, "workspace.json"))
	if err != nil {
		return r, fmt.Errorf("workspace ownership ledger unavailable; preserve history: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&r); err != nil {
		return r, err
	}
	var trailing any
	if err = dec.Decode(&trailing); err != io.EOF {
		return r, errors.New("damaged workspace ledger suffix")
	}
	if r.Schema != workspaceSchema || r.ID != w.id || r.Identity != w.identity || r.Source != w.source || r.Directory != filepath.Join(w.root, "checkout") || r.Branch != "refs/heads/dk-workflows/"+w.id || !oid.MatchString(r.Base) || !filepath.IsAbs(r.Common) || r.CommonIdentity == "" || !workspaceDigest.MatchString(r.SourceFingerprint) || r.Owned == nil || r.SourceChanges == nil {
		return r, errors.New("damaged workspace ownership ledger")
	}
	if r.State != "prepared" && r.State != "branch" && r.State != "ready" {
		return r, errors.New("unsupported workspace state")
	}
	if r.State == "ready" && (r.Expected == nil || r.Expected.Head != r.Base || r.Expected.Ref != r.Branch || r.Expected.Files == nil || r.Expected.Staged == nil) {
		return r, errors.New("damaged workspace expected state")
	}
	if r.Recreating && (r.State != "ready" || len(r.Owned) != 0) {
		return r, errors.New("invalid workspace recreation intent")
	}
	if r.State == "ready" && (r.WorktreeIdentity == "" || !filepath.IsAbs(r.GitDirectory)) {
		return r, errors.New("missing physical workspace identity")
	}
	if r.State != "ready" && (r.Expected != nil || len(r.Owned) != 0 || r.WorktreeIdentity != "" || r.GitDirectory != "") {
		return r, errors.New("invalid pending workspace ownership")
	}
	for i, p := range r.Owned {
		if !safeWorkspacePath(p) || i > 0 && r.Owned[i-1] >= p {
			return r, errors.New("invalid owned workspace path")
		}
	}
	if len(r.RetiredCommits) > 256 {
		return r, errors.New("retired commit history exceeds bound")
	}
	retired := map[string]bool{}
	for _, id := range r.RetiredCommits {
		if !workspaceDigest.MatchString(id) || retired[id] || id == r.Commit {
			return r, errors.New("damaged retired commit history")
		}
		retired[id] = true
		old, e := w.loadCommit(id)
		if e != nil || old.State != "not-applied" {
			return r, errors.New("retired commit lost original record")
		}
	}
	if err := w.validateHistory(r); err != nil {
		return r, err
	}
	return r, nil
}
func (r workspaceRecord) info() WorkspaceInfo {
	return WorkspaceInfo{r.Directory, r.Branch, r.Base, r.SourceChanges, r.Owned}
}

// Recover reconciles an interrupted create by exact branch reflog ownership and
// native worktree registration. It never resets, stashes, cleans or imports dirt.
func (w *Workspace) Recover(ctx context.Context, integrationAdmission ...bool) (WorkspaceInfo, error) {
	if _, _, err := w.ReconcileCommits(ctx); err != nil {
		return WorkspaceInfo{}, err
	}
	if _, err := w.ReconcileIntegration(ctx); err != nil {
		var conflict *IntegrationConflictError
		if !errors.As(err, &conflict) {
			return WorkspaceInfo{}, err
		}
	}
	if err := workspaceEnvironment(); err != nil {
		return WorkspaceInfo{}, err
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return WorkspaceInfo{}, err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return WorkspaceInfo{}, err
	}
	common, err := canonicalGitPath(ctx, r.Source, "--git-common-dir")
	if err != nil || common != r.Common {
		return r.info(), errors.New("workspace repository identity changed")
	}
	commonIdentity, err := storage.DirectoryIdentity(common)
	if err != nil || commonIdentity != r.CommonIdentity {
		return r.info(), errors.New("workspace repository was replaced")
	}
	marker := "dk-workflows workspace " + r.ID
	branch, branchErr := workspaceCommit(ctx, r.Source, r.Branch)
	if branchErr != nil {
		if r.State != "prepared" {
			return r.info(), errors.New("owned branch disappeared; preserve history")
		}
		// Git's zero lease refuses collisions, including branches at the same commit.
		if _, err = workspaceGit(ctx, r.Source, "update-ref", "--create-reflog", "-m", marker, r.Branch, r.Base, strings.Repeat("0", len(r.Base))); err != nil {
			return r.info(), err
		}
		branch = r.Base
	}
	if branch != r.Base {
		return r.info(), errors.New("workspace branch changed; external history requires reconciliation")
	}
	if r.State == "prepared" {
		raw, err := workspaceGit(ctx, r.Source, "reflog", "show", "--format=%H%x00%gs", r.Branch)
		if err != nil || strings.TrimSpace(string(raw)) != r.Base+"\x00"+marker {
			return r.info(), errors.New("workspace branch collision; ownership cannot be established")
		}
		r.State = "branch"
		if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
			return r.info(), err
		}
	}
	if _, err = os.Lstat(r.Directory); errors.Is(err, os.ErrNotExist) {
		if r.ForeignPending || r.State == "ready" && len(r.Owned) > 0 {
			return r.info(), errors.New("deleted workspace has owned or observed foreign effects; preserve ledger and branch for reconciliation")
		}
		if r.State == "ready" && !r.Recreating {
			r.Recreating = true
			if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
				return r.info(), err
			}
		}
		// Only remove this registered, absent worktree. Never prune other worktrees.
		// No force: a concurrently reappearing dirty directory must be preserved.
		registered, err := registeredWorktree(ctx, r.Source, r.Directory, r.Branch)
		if err != nil {
			return r.info(), err
		}
		if registered {
			if _, err = workspaceGit(ctx, r.Source, "worktree", "remove", r.Directory); err != nil {
				return r.info(), err
			}
		}
		if _, err = workspaceGit(ctx, r.Source, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--", r.Directory, strings.TrimPrefix(r.Branch, "refs/heads/")); err != nil {
			return r.info(), err
		}
	} else if err != nil {
		return r.info(), err
	}
	if err = w.verifyIdentity(ctx, r); err != nil {
		return r.info(), err
	}
	snap, err := inspectWorkspaceWithModes(ctx, r.Directory, r.Expected)
	if err != nil {
		return r.info(), errors.Join(err, w.rememberUncertain(&r, err))
	}
	if r.State != "ready" {
		changes, err := sourceChanges(ctx, r.Directory)
		if err != nil || len(changes) != 0 {
			return r.info(), errors.Join(errors.New("new workspace contains foreign changes; preserve interrupted creation"), w.rememberForeign(&r, snap))
		}
		if snap.Head != r.Base || snap.Ref != r.Branch {
			return r.info(), errors.New("workspace branch moved during creation")
		}
		r.Expected = &snap
		r.Initial = value.MustDigest(snap)
		r.WorktreeIdentity, err = storage.DirectoryIdentity(r.Directory)
		if err != nil {
			return r.info(), err
		}
		r.GitDirectory, err = canonicalGitPath(ctx, r.Directory, "--absolute-git-dir")
		if err != nil {
			return r.info(), err
		}
		r.State = "ready"
		if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
			return r.info(), err
		}
	} else if !value.Equal(*r.Expected, snap) {
		evidenceErr := w.rememberForeign(&r, snap)
		// This grants only routing into the live controller, whose integration gate
		// precedes ordinary workspace admission. It grants no ownership or editing.
		if len(integrationAdmission) > 0 && integrationAdmission[0] && evidenceErr == nil && snap.Head == r.Base && snap.Ref == r.Branch {
			return r.info(), nil
		}
		return r.info(), errors.Join(errors.New("workspace has foreign or concurrent changes; preserve content for reconciliation"), evidenceErr)
	}
	if r.Recreating {
		r.WorktreeIdentity, err = storage.DirectoryIdentity(r.Directory)
		if err != nil {
			return r.info(), err
		}
		r.GitDirectory, err = canonicalGitPath(ctx, r.Directory, "--absolute-git-dir")
		if err != nil {
			return r.info(), err
		}
		r.Recreating = false
		if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
			return r.info(), err
		}
	}
	return r.info(), nil
}
func registeredWorktree(ctx context.Context, source, dir, branch string) (bool, error) {
	raw, err := workspaceGit(ctx, source, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	found := false
	for _, record := range bytes.Split(raw, []byte{0, 0}) {
		fields := bytes.Split(record, []byte{0})
		if len(fields) == 0 || string(fields[0]) != "worktree "+dir {
			continue
		}
		if found {
			return false, errors.New("duplicate worktree registrations")
		}
		found = true
		ok := false
		for _, f := range fields {
			if string(f) == "branch "+branch {
				ok = true
			}
			if bytes.HasPrefix(f, []byte("locked")) {
				return false, errors.New("owned worktree is locked")
			}
		}
		if !ok {
			return false, errors.New("workspace registration branch collision")
		}
	}
	return found, nil
}
func (w *Workspace) verifyIdentity(ctx context.Context, r workspaceRecord) error {
	commonIdentity, err := storage.DirectoryIdentity(r.Common)
	if err != nil || commonIdentity != r.CommonIdentity {
		return errors.New("workspace repository was replaced")
	}
	raw, err := workspaceGit(ctx, r.Source, "reflog", "show", "--max-count=1", "--format=%H%x00%gs", r.Branch)
	marker := r.Base + "\x00dk-workflows workspace " + r.ID
	for id, depth := r.Integration, 0; id != ""; depth++ {
		if depth >= 100000 {
			return errors.New("integration ownership history exceeds bound")
		}
		record, e := w.loadIntegration(id)
		if e != nil {
			return e
		}
		if record.Plan.Commit == r.Base && record.Plan.Commit != record.Plan.Ours && (record.State == "applied" || record.State == "applying") {
			marker = r.Base + "\x00dk-workflows integration " + record.Plan.ID
			break
		}
		id = record.Plan.Previous
	}

	if r.Commit != "" {
		cr, e := w.loadCommit(r.Commit)
		if e != nil {
			return e
		}
		p := cr.Plan
		if (cr.State == "applying" || cr.State == "applied" || cr.State == "uncertain") && (r.Base == p.Before.Head || r.Base == p.After.Head) && strings.TrimSpace(string(raw)) == p.After.Head+"\x00dk-workflows commit "+p.ID {
			marker = p.After.Head + "\x00dk-workflows commit " + p.ID
		}
	}

	if err == nil && strings.TrimSpace(string(raw)) != marker && r.Receipt != "" {
		previous, e := w.previousCommitOwner(r)
		if e != nil {
			return e
		}
		if previous != "" && strings.TrimSpace(string(raw)) == previous {
			marker = previous
		}
	}
	if err != nil || strings.TrimSpace(string(raw)) != marker {
		return errors.New("workspace branch ownership changed")
	}
	if r.State == "ready" && !r.Recreating {
		identity, err := storage.DirectoryIdentity(r.Directory)
		if err != nil || identity != r.WorktreeIdentity {
			return errors.New("workspace directory was replaced")
		}
		gitdir, err := canonicalGitPath(ctx, r.Directory, "--absolute-git-dir")
		if err != nil || gitdir != r.GitDirectory {
			return errors.New("workspace Git administration changed")
		}
	}
	actual, err := filepath.EvalSymlinks(r.Directory)
	if err != nil || actual != r.Directory {
		return errors.New("workspace path identity changed")
	}
	common, err := canonicalGitPath(ctx, r.Directory, "--git-common-dir")
	if err != nil || common != r.Common {
		return errors.New("workspace repository collision")
	}
	top, err := canonicalGitPath(ctx, r.Directory, "--show-toplevel")
	if err != nil || top != r.Directory {
		return errors.New("workspace checkout collision")
	}
	registered, err := registeredWorktree(ctx, r.Source, r.Directory, r.Branch)
	if err != nil {
		return err
	}
	if !registered {
		return errors.New("workspace is not registered to this request")
	}
	return nil
}

// VerifyCheckout checks an existing assignment without creating or recovering
// a worktree. The caller must still check current contents at effect boundaries.
func (w *Workspace) VerifyCheckout(ctx context.Context, directory string) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	if r.State != "ready" || r.Recreating || r.Directory != directory {
		return errors.New("runtime directory differs from the ready managed checkout")
	}
	return w.verifyIdentity(ctx, r)
}

// Check is shared by admission, acceptance, validation, staging and publication.
// It compares index entries as well as file bytes/modes and branch history.
func (w *Workspace) Check(ctx context.Context, boundary string) error {
	_, err := w.checkedSnapshot(ctx, boundary)
	return err
}

// CheckBetweenEffects waits for cooperating source effects to record ownership
// before observing their resulting bytes. Call only outside effect controllers,
// which already hold these locks. The physical source locks precede the ledger
// lock, matching effect application and receipt acceptance.
func (w *Workspace) CheckBetweenEffects(ctx context.Context, boundary string) error {
	if err := workspaceEnvironment(); err != nil {
		return err
	}
	r, err := w.load()
	if err != nil {
		return err
	}
	unlock, err := LockSourceEdits(ctx, filepath.Dir(filepath.Dir(w.root)), r.Directory, nil)
	if err != nil {
		return err
	}
	defer unlock()
	return w.Check(ctx, boundary)
}

func (w *Workspace) checkedSnapshot(ctx context.Context, boundary string) (WorkspaceSnapshot, error) {
	if err := workspaceEnvironment(); err != nil {
		return WorkspaceSnapshot{}, err
	}
	switch boundary {
	case "admission", "acceptance", "validation", "staging", "publication", "editing":
	default:
		return WorkspaceSnapshot{}, errors.New("unknown workspace boundary")
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return WorkspaceSnapshot{}, err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return WorkspaceSnapshot{}, err
	}
	if r.Commit != "" {
		record, e := w.loadCommit(r.Commit)
		if e != nil {
			return WorkspaceSnapshot{}, e
		}
		if record.State == "applying" || record.State == "uncertain" {
			return WorkspaceSnapshot{}, errors.New("commit preparation requires reconciliation")
		}
	}
	if r.Integration != "" {
		record, e := w.loadIntegration(r.Integration)
		if e != nil {
			return WorkspaceSnapshot{}, e
		}
		if record.State == "applying" || record.State == "uncertain" {
			return WorkspaceSnapshot{}, errors.New("integration requires reconciliation")
		}
	}
	if r.State != "ready" || r.Recreating {
		return WorkspaceSnapshot{}, errors.New("workspace creation needs recovery")
	}
	if err = w.verifyIdentity(ctx, r); err != nil {
		return WorkspaceSnapshot{}, err
	}
	snap, err := inspectWorkspaceWithModes(ctx, r.Directory, r.Expected)
	if err != nil {
		return WorkspaceSnapshot{}, errors.Join(err, w.rememberUncertain(&r, err))
	}
	if !value.Equal(*r.Expected, snap) {
		return WorkspaceSnapshot{}, errors.Join(fmt.Errorf("%s blocked by foreign or concurrent workspace changes", boundary), w.rememberForeign(&r, snap))
	}
	if r.ForeignPending {
		r.ForeignPending = false
		if err := storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
			return WorkspaceSnapshot{}, err
		}
	}
	return snap, nil
}

// AcceptOwned admits only explicit controller effect receipts. Callers supply
// the exact admitted before snapshot and authorized resulting snapshot; all unexpected
// paths, index changes and history movement fail closed. No broker exposes this
// capability to models. The after snapshot must describe the intended effect,
// never ownership inferred from observed dirt. Managed write/commit effects are
// separate controllers.
func (w *Workspace) AcceptOwned(ctx context.Context, before, after WorkspaceSnapshot, paths []string) error {
	if err := workspaceEnvironment(); err != nil {
		return err
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	// A lost task receipt may follow durable ownership acceptance. Reconcile
	// that same exact owned snapshot without appending a second ownership receipt.
	if r.State == "ready" && !r.Recreating && value.Equal(r.Expected, &after) {
		current, err := inspectWorkspaceWithModes(ctx, r.Directory, &after)
		if err != nil {
			return err
		}
		owned := map[string]bool{}
		for _, p := range r.Owned {
			owned[p] = true
		}
		all := true
		for _, p := range paths {
			if !owned[p] {
				all = false
			}
		}
		if all && value.Equal(current, after) {
			return w.verifyIdentity(ctx, r)
		}
	}
	if r.State != "ready" || r.Recreating || !value.Equal(r.Expected, &before) {
		return errors.New("effect receipt does not match admitted workspace")
	}
	if err = w.verifyIdentity(ctx, r); err != nil {
		return err
	}
	current, err := inspectWorkspaceWithModes(ctx, r.Directory, &after)
	if err != nil {
		return errors.Join(err, w.rememberUncertain(&r, err))
	}
	if !value.Equal(current, after) || after.Head != before.Head || after.Ref != before.Ref {
		return errors.Join(errors.New("concurrent workspace change invalidated effect receipt"), w.rememberForeign(&r, current))
	}
	allowed := map[string]bool{}
	for _, p := range paths {
		if !safeWorkspacePath(p) || allowed[p] {
			return errors.Join(errors.New("invalid effect path"), w.rememberForeign(&r, current))
		}
		allowed[p] = true
	}
	if err = w.checkSourceOwnership(ctx, r, paths); err != nil {
		return err
	}
	changed := changedWorkspacePaths(before, after)
	if len(changed) != len(allowed) {
		return errors.Join(errors.New("effect receipt paths do not match changes"), w.rememberForeign(&r, current))
	}
	owned := map[string]bool{}
	for _, p := range r.Owned {
		owned[p] = true
	}
	for _, p := range changed {
		if !allowed[p] {
			return errors.Join(errors.New("foreign change outside effect receipt"), w.rememberForeign(&r, current))
		}
		owned[p] = true
	}
	receipt := value.Map{"schema": 1, "before": value.MustDigest(before), "after": value.MustDigest(after), "paths": changed, "previous": r.Receipt}
	receiptID, err := w.saveEvidence("receipts", receipt)
	if err != nil {
		return err
	}
	r.Receipt = receiptID
	r.ForeignPending = false
	r.Owned = []string{}
	for p := range owned {
		r.Owned = append(r.Owned, p)
	}
	sort.Strings(r.Owned)
	r.Expected = &after
	return storage.Write(filepath.Join(w.root, "workspace.json"), r)
}
func changedWorkspacePaths(a, b WorkspaceSnapshot) []string {
	all := map[string]bool{}
	for p := range a.Files {
		all[p] = true
	}
	for p := range b.Files {
		all[p] = true
	}
	for p := range a.Staged {
		all[p] = true
	}
	for p := range b.Staged {
		all[p] = true
	}
	result := []string{}
	for p := range all {
		x, xok := a.Files[p]
		y, yok := b.Files[p]
		if xok != yok || !value.Equal(x, y) || a.Staged[p] != b.Staged[p] {
			result = append(result, p)
		}
	}
	sort.Strings(result)
	return result
}
func safeWorkspacePath(p string) bool {
	return p != "" && utf8.ValidString(p) && !strings.ContainsRune(p, 0) && !filepath.IsAbs(p) && filepath.ToSlash(filepath.Clean(p)) == p && p != ".." && !strings.HasPrefix(p, "../") && p != ".git" && !strings.HasPrefix(p, ".git/")
}

// InspectWorkspace records every tracked/index entry and untracked file,
// including ignored files, rename endpoints, executable bits and symlink targets.
// Two identical observations bound detection; external writers do not share our
// lock, so checks must be repeated immediately around each eventual effect.
func InspectWorkspace(ctx context.Context, dir string) (WorkspaceSnapshot, error) {
	return inspectWorkspaceWithModes(ctx, dir, nil)
}

// Snapshot observes the admitted representation, including mode pins from prior
// effects. New receipts extend it without changing historical snapshot hashes.
func (w *Workspace) Snapshot(ctx context.Context) (WorkspaceSnapshot, error) {
	return w.checkedSnapshot(ctx, "editing")
}

func inspectWorkspaceWithModes(ctx context.Context, dir string, modes *WorkspaceSnapshot) (WorkspaceSnapshot, error) {
	if err := workspaceEnvironment(); err != nil {
		return WorkspaceSnapshot{}, err
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return WorkspaceSnapshot{}, err
	}
	dir = physical
	a, err := inspectWorkspace(ctx, dir, modes)
	if err != nil {
		return a, err
	}
	b, err := inspectWorkspace(ctx, dir, modes)
	if err != nil {
		return b, err
	}
	if !value.Equal(a, b) {
		return b, errors.New("workspace changed during observation")
	}
	return b, nil
}
func inspectWorkspaceIndex(ctx context.Context, dir string) (WorkspaceSnapshot, error) {
	s := WorkspaceSnapshot{Files: map[string]FileState{}, Staged: map[string]string{}}
	var err error
	s.Head, err = workspaceCommit(ctx, dir, "HEAD")
	if err != nil {
		return s, err
	}
	ref, err := workspaceGit(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err == nil {
		s.Ref = strings.TrimSpace(string(ref))
	}
	raw, err := workspaceGit(ctx, dir, "ls-files", "--stage", "-v", "-z")
	if err != nil {
		return s, err
	}
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		header, path, ok := bytes.Cut(entry, []byte{'\t'})
		p := string(path)
		if !ok || !safeWorkspacePath(p) {
			return s, errors.New("invalid index path")
		}
		fields := strings.Fields(string(header))
		if len(fields) != 4 || fields[1] == "160000" || !oid.MatchString(fields[2]) {
			return s, errors.New("unsupported index entry (submodules require reconciliation)")
		}
		state := s.Files[p]
		state.Index = append(state.Index, string(header))
		s.Files[p] = state
	}
	raw, err = workspaceGit(ctx, dir, "diff", "--cached", "--raw", "-z", "--no-abbrev", "--no-ext-diff", "--no-textconv", "--no-relative", "--no-renames", "--ita-invisible-in-index", s.Head, "--")
	if err != nil {
		return s, err
	}
	s.Staged, err = parseStagedWorkspace(raw)
	if err != nil {
		return s, err
	}
	inventory := len(s.Files)
	for path := range s.Staged {
		if _, exists := s.Files[path]; !exists {
			inventory++
		}
	}
	if inventory > 100000 {
		return s, errors.New("workspace index file limit exceeded")
	}
	return s, nil
}
func inspectWorkspace(ctx context.Context, dir string, modes *WorkspaceSnapshot) (WorkspaceSnapshot, error) {
	s, err := inspectWorkspaceIndex(ctx, dir)
	if err != nil {
		return s, err
	}
	var raw []byte
	for _, args := range [][]string{{"ls-files", "--others", "--exclude-standard", "-z"}, {"ls-files", "--others", "--ignored", "--exclude-standard", "-z"}} {
		raw, err = workspaceGit(ctx, dir, args...)
		if err != nil {
			return s, err
		}
		for _, path := range bytes.Split(raw, []byte{0}) {
			if len(path) == 0 {
				continue
			}
			p := string(path)
			if !safeWorkspacePath(p) {
				return s, errors.New("invalid untracked path")
			}
			if _, ok := s.Files[p]; !ok {
				s.Files[p] = FileState{}
			}
		}
	}
	inventory := len(s.Files)
	for p := range s.Staged {
		if _, ok := s.Files[p]; !ok {
			inventory++
		}
	}
	if inventory > 100000 {
		return s, errors.New("workspace file limit exceeded")
	}
	for p, state := range s.Files {
		path := filepath.Join(dir, filepath.FromSlash(p))
		parent, err := storage.ResolveExisting(filepath.Dir(path))
		if storage.IsNotDirectory(err) {
			// A regular file may now obscure indexed descendants. Verify
			// the nearest existing ancestor before accepting a missing path.
			parent, err = integrationPhysicalParent(filepath.Dir(path))
		}
		if err != nil {
			return s, err
		}
		if parent != filepath.Dir(path) {
			return s, errors.New("workspace files cannot traverse directory aliases")
		}
		rel, err := filepath.Rel(dir, parent)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return s, errors.New("workspace file escapes checkout")
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || storage.IsNotDirectory(err) {
			state.Kind = "missing"
			s.Files[p] = state
			continue
		}
		if err != nil {
			return s, err
		}
		switch {
		case info.Mode().IsRegular():
			data, mode, err := storage.ReadRegular(path, 64<<20)
			if err != nil {
				return s, err
			}
			state.Kind = "file"
			state.Hash = value.Hash(data)
			state.Executable = mode&0100 != 0
			if modes != nil && modes.Files[p].Mode != nil {
				full := uint32(mode)
				state.Mode = &full
			}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return s, err
			}
			state.Kind = "symlink"
			state.Hash = value.Hash([]byte(target))
		default:
			return s, errors.New("unsupported workspace file type")
		}
		s.Files[p] = state
	}
	return s, nil
}

// Content-addressed compact receipts retain provenance without copying files or
// conversations. A missing/corrupt chain cannot silently renew ownership.
func (w *Workspace) saveEvidence(kind string, evidence value.Map) (string, error) {
	id := value.MustDigest(evidence)
	path := filepath.Join(w.root, kind, id+".json")
	if raw, err := os.ReadFile(path); err == nil {
		parsed, err := value.Object(raw)
		if err != nil || value.MustDigest(parsed) != id {
			return "", errors.New("damaged workspace evidence")
		}
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return id, storage.Write(path, evidence)
}
func (w *Workspace) readEvidence(kind, id string) (value.Map, error) {
	if !workspaceDigest.MatchString(id) {
		return nil, errors.New("invalid workspace evidence reference")
	}
	m, err := storage.Read(filepath.Join(w.root, kind, id+".json"))
	if err != nil {
		return nil, err
	}
	if value.MustDigest(m) != id || !value.Equal(m["schema"], 1) {
		return nil, errors.New("damaged workspace evidence")
	}
	return m, nil
}
func (w *Workspace) rememberForeign(r *workspaceRecord, snap WorkspaceSnapshot) error {
	paths := []string{}
	if r.Expected != nil {
		paths = changedWorkspacePaths(*r.Expected, snap)
	}
	evidence := value.Map{"schema": 1, "observed": value.MustDigest(snap), "paths": paths, "head": snap.Head, "ref": snap.Ref}
	id, err := w.saveEvidence("foreign", evidence)
	if err != nil {
		return err
	}
	r.Foreign = id
	r.ForeignPending = true
	return storage.Write(filepath.Join(w.root, "workspace.json"), r)
}
func (w *Workspace) validateHistory(r workspaceRecord) error {
	if r.Foreign != "" {
		if _, err := w.readEvidence("foreign", r.Foreign); err != nil {
			return err
		}
	} else if r.ForeignPending {
		return errors.New("missing foreign observation evidence")
	}
	if r.State != "ready" {
		if r.Initial != "" || r.Receipt != "" {
			return errors.New("pending workspace has effect history")
		}
		return nil
	}
	if !workspaceDigest.MatchString(r.Initial) {
		return errors.New("missing initial workspace evidence")
	}
	for p, header := range r.Expected.Staged {
		if !safeWorkspacePath(p) || !validStagedWorkspace(header) {
			return errors.New("invalid expected staged semantics")
		}
	}
	for p, state := range r.Expected.Files {
		if !safeWorkspacePath(p) {
			return errors.New("invalid expected workspace path")
		}
		if state.Kind != "file" && state.Kind != "missing" && state.Kind != "symlink" {
			return errors.New("invalid expected file kind")
		}
		if state.Mode != nil && (state.Kind != "file" || *state.Mode & ^uint32(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || state.Executable != (*state.Mode&0100 != 0)) {
			return errors.New("invalid expected file mode")
		}
		if state.Kind != "missing" && !workspaceDigest.MatchString(state.Hash) {
			return errors.New("invalid expected file fingerprint")
		}
	}
	expected := value.MustDigest(*r.Expected)
	owned := map[string]bool{}
	seen := map[string]bool{}
	for receipt := r.Receipt; receipt != ""; {
		if seen[receipt] || len(seen) >= 100000 {
			return errors.New("invalid workspace receipt chain")
		}
		seen[receipt] = true
		m, err := w.readEvidence("receipts", receipt)
		if err != nil {
			return err
		}
		if raw, present := m["commit_preparation"]; present {
			cr, e := w.loadCommit(value.String(raw))
			if e != nil {
				return e
			}
			p := cr.Plan
			if (cr.State != "applied" && cr.State != "applying") || m["after"] != value.MustDigest(p.After) || m["before"] != value.MustDigest(p.Before) || m["previous"] != p.ReceiptBefore || !value.Equal(m["paths"], p.ReceiptPaths) {
				return errors.New("commit receipt lost original provenance")
			}
		}
		if raw, present := m["integration"]; present {
			planRecord, e := w.loadIntegration(value.String(raw))
			if e != nil {
				return e
			}
			plan := planRecord.Plan
			paths := []string{}
			for _, c := range plan.Changes {
				paths = append(paths, c.Path)
			}
			if (planRecord.State != "applied" && planRecord.State != "applying") || m["after"] != value.MustDigest(plan.After) || m["before"] != plan.OwnershipBefore || m["previous"] != plan.ReceiptBefore || !value.Equal(paths, m["paths"]) || !value.Equal(plan.ForeignPreserved, m["foreign_preserved"]) {
				return errors.New("integration receipt lost original intent or ownership provenance")
			}
		}
		if m["after"] != expected || !workspaceDigest.MatchString(value.String(m["before"])) {
			return errors.New("workspace receipt provenance mismatch")
		}
		for _, raw := range value.List(m["paths"]) {
			p := value.String(raw)
			if !safeWorkspacePath(p) {
				return errors.New("invalid owned receipt path")
			}
			owned[p] = true
		}
		expected = value.String(m["before"])
		receipt = value.String(m["previous"])
	}
	if expected != r.Initial || len(owned) != len(r.Owned) {
		return errors.New("workspace ownership history mismatch")
	}
	for _, p := range r.Owned {
		if !owned[p] {
			return errors.New("owned path missing receipt")
		}
	}
	return nil
}

func (w *Workspace) rememberUncertain(r *workspaceRecord, observationErr error) error {
	id, err := w.saveEvidence("foreign", value.Map{"schema": 1, "observation_error": observationErr.Error()})
	if err != nil {
		return err
	}
	r.Foreign = id
	r.ForeignPending = true
	return storage.Write(filepath.Join(w.root, "workspace.json"), r)
}

var stagedMode = regexp.MustCompile(`^(?:000000|100644|100755|120000)$`)

func validStagedWorkspace(header string) bool {
	fields := strings.Fields(header)
	return len(fields) == 5 && strings.HasPrefix(fields[0], ":") && stagedMode.MatchString(strings.TrimPrefix(fields[0], ":")) && stagedMode.MatchString(fields[1]) && oid.MatchString(fields[2]) && oid.MatchString(fields[3]) && len(fields[4]) == 1 && strings.Contains("ADMTU", fields[4])
}
func parseStagedWorkspace(raw []byte) (map[string]string, error) {
	result := map[string]string{}
	if len(raw) == 0 {
		return result, nil
	}
	if raw[len(raw)-1] != 0 {
		return nil, errors.New("truncated cached Git diff")
	}
	records := bytes.Split(raw, []byte{0})
	for i := 0; i < len(records)-1; i += 2 {
		if i+1 >= len(records)-1 {
			return nil, errors.New("truncated cached Git path")
		}
		header, path := string(records[i]), string(records[i+1])
		if !safeWorkspacePath(path) || !validStagedWorkspace(header) {
			return nil, errors.New("unsupported cached Git diff entry")
		}
		if _, exists := result[path]; exists {
			return nil, errors.New("duplicate cached Git path")
		}
		result[path] = header
	}
	return result, nil
}

// InspectWorkspaceAssignment reads existing ownership evidence without recovery,
// Git mutations or a synthesized ledger. Missing/damaged/newer history is an error.
func InspectWorkspaceAssignment(loc storage.Locations, id string) (source, identity string, err error) {
	if !workspaceID.MatchString(id) {
		return "", "", errors.New("invalid workspace id")
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return "", "", err
	}
	raw, err := storage.Read(filepath.Join(root, "managed-workspaces", id, "workspace.json"))
	if err != nil {
		return "", "", err
	}
	source, identity = value.String(raw["source"]), value.String(raw["identity"])
	w, err := OpenWorkspace(loc, id, source, identity)
	if err != nil {
		return "", "", err
	}
	if _, err = w.load(); err != nil {
		return "", "", err
	}
	return source, identity, nil
}
