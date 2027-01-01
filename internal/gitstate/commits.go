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
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CommitGroup is a bounded semantic proposal. Go proves exact coverage and
// constructs its tree; a model cannot supply a staged tree or Git invocation.
type CommitGroup struct {
	Paths   []string `json:"paths"`
	Message string   `json:"message"`
}
type CommitScope struct {
	RewritePasses         []value.Map
	PolicyProof           *CommitPolicyProof
	Implementation        value.Map
	Task, Base, Governing string
	Assessment            value.Map
	Rules                 CommitRules
	RewriteSources        map[string]string
	// PlanningFault is a Go-only interruption hook; it is never a model input or persisted authority.
	PlanningFault              func(string, CommitPlan) error
	PublishedHead, PullRequest string

	AssessmentCompletion *tasks.CommitAssessmentCompletion
}
type CommitPlan struct {
	RewritePasses       []value.Map        `json:"rewrite_passes,omitempty"`
	PolicyProof         *CommitPolicyProof `json:"policy_proof,omitempty"`
	Implementation      value.Map          `json:"implementation,omitempty"`
	Assessment          value.Map          `json:"assessment,omitempty"`
	Version             int                `json:"version"`
	ID                  string             `json:"id"`
	Task                string             `json:"task"`
	Base                string             `json:"base"`
	Governing           string             `json:"governing"`
	Rules               CommitRules        `json:"rules"`
	Before              WorkspaceSnapshot  `json:"before"`
	After               WorkspaceSnapshot  `json:"after"`
	Paths               []string           `json:"paths"`
	Groups              []CommitGroup      `json:"groups"`
	Commits             []string           `json:"commits"`
	Tree                string             `json:"tree"`
	ReceiptBefore       string             `json:"receipt_before"`
	Parents             map[string]string  `json:"parents"`
	IndexBefore         string             `json:"index_before"`
	IndexAfter          string             `json:"index_after"`
	IndexMode           uint32             `json:"index_mode"`
	RewriteSources      map[string]string  `json:"rewrite_sources,omitempty"`
	PublishedHead       string             `json:"published_head,omitempty"`
	PullRequest         string             `json:"pull_request,omitempty"`
	RewriteSource       string             `json:"rewrite_source,omitempty"`
	RewriteGroups       []RewriteGroup     `json:"rewrite_groups,omitempty"`
	Mapping             []RewriteMapping   `json:"mapping,omitempty"`
	OriginalHead        string             `json:"original_head,omitempty"`
	ReceiptPaths        []string           `json:"receipt_paths"`
	SeriesFingerprint   string             `json:"series_fingerprint"`
	OriginalFingerprint string             `json:"original_fingerprint,omitempty"`

	AssessmentCompletion *tasks.CommitAssessmentCompletion `json:"assessment_completion,omitempty"`
}
type commitRecord struct {
	Version int        `json:"version"`
	Plan    CommitPlan `json:"plan"`
	State   string     `json:"state"`
}
type CommitGate func(context.Context, CommitPlan, string) error

func (w *Workspace) commitPath(id string) string { return filepath.Join(w.root, "commits", id+".json") }

const commitRecordLimit = 32 << 20

func (w *Workspace) saveCommit(r commitRecord) error {
	raw, e := value.Canonical(r)
	if e != nil {
		return e
	}
	// All supported disposition strings are plain ASCII; reserve the longest
	// state's encoded width so an admitted record fits every recovery write too.
	switch r.State {
	case "prepared", "applying", "applied", "not-applied", "uncertain":
	default:
		return errors.New("unknown commit disposition")
	}
	largest := len(raw) + 1 + len("not-applied") - len(r.State)
	if len(raw)+1 > commitRecordLimit || largest > commitRecordLimit {
		return errors.New("encoded commit preparation exceeds retained record limit")
	}
	return storage.Atomic(w.commitPath(r.Plan.ID), append(raw, '\n'))
}
func (w *Workspace) loadCommit(id string) (commitRecord, error) {
	var r commitRecord
	if !workspaceDigest.MatchString(id) {
		return r, errors.New("invalid commit preparation identity")
	}
	raw, _, e := storage.ReadRegular(w.commitPath(id), commitRecordLimit)
	if e != nil {
		return r, e
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e = d.Decode(&r); e != nil {
		return r, e
	}
	if d.Decode(new(any)) != io.EOF {
		return r, errors.New("commit record suffix")
	}
	p := r.Plan
	p.ID = ""
	if r.Version != 1 || p.Version != 1 || value.MustDigest(p) != id || r.Plan.Before.Files == nil || r.Plan.After.Files == nil || len(r.Plan.Commits) == 0 || r.Plan.Rules.Validate() != nil || !workspaceDigest.MatchString(r.Plan.SeriesFingerprint) || !workspaceDigest.MatchString(r.Plan.IndexBefore) || !workspaceDigest.MatchString(r.Plan.IndexAfter) || !oid.MatchString(r.Plan.Tree) || r.Plan.Parents == nil || r.Plan.Paths == nil || r.Plan.ReceiptPaths == nil {
		return r, errors.New("damaged or unsupported commit preparation")
	}
	switch r.State {
	case "prepared", "applying", "applied", "not-applied", "uncertain":
	default:
		return r, errors.New("unknown commit disposition")
	}
	return r, nil
}
func (w *Workspace) commitIndexPath(hash string) string {
	return filepath.Join(w.root, "commits", "index-"+hash)
}
func (w *Workspace) retainCommitIndex(raw []byte) (string, error) {
	h := value.Hash(raw)
	p := w.commitIndexPath(h)
	if existing, _, e := readCommitIndex(p); e == nil {
		if !bytes.Equal(existing, raw) {
			return "", errors.New("damaged retained commit index")
		}
		return h, nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	if e := storage.Atomic(p, raw); e != nil {
		return "", e
	}
	return h, nil
}
func readCommitIndex(path string) ([]byte, os.FileMode, error) {
	return storage.ReadRegular(path, 16<<20)
}

// CommitChanges returns only current accepted owned postimages differing from
// HEAD. Receipt-derived foreign exclusions override historical owned names.
func (w *Workspace) CommitChanges(ctx context.Context) (WorkspaceSnapshot, []string, error) {
	before, e := w.checkedSnapshot(ctx, "staging")
	if e != nil {
		return before, nil, e
	}
	r, e := w.load()
	if e != nil {
		return before, nil, e
	}
	paths, e := w.commitOwnedPaths(ctx, r, before)
	return before, paths, e
}
func (w *Workspace) commitOwnedPaths(ctx context.Context, r workspaceRecord, before WorkspaceSnapshot) ([]string, error) {
	tree, e := integrationTree(ctx, r.Directory, before.Head)
	if e != nil {
		return nil, e
	}
	protected, e := w.protectedForeignPaths(ctx, r)
	if e != nil {
		return nil, e
	}
	paths := []string{}
owned:
	for _, p := range r.Owned {
		for foreign := range protected {
			if integrationPathsOverlap(p, foreign) {
				continue owned
			}
		}
		s := before.Files[p]
		f, e := integrationFileState(ctx, r.Directory, tree[p])
		if e != nil {
			return nil, e
		}
		if s.Kind == "missing" || s.Kind == "" {
			if tree[p].Blob != "" {
				paths = append(paths, p)
			}
			continue
		}
		if s.Kind != "file" {
			return nil, errors.New("owned commit resource must be regular file")
		}
		fullModeChange := s.Mode != nil && *s.Mode != integrationMode(tree[p])
		if fullModeChange {
			for receipt := r.Receipt; receipt != ""; {
				m, e := w.readEvidence("receipts", receipt)
				if e != nil {
					return nil, e
				}
				if id := value.String(m["commit_preparation"]); id != "" {
					cr, e := w.loadCommit(id)
					if e != nil {
						return nil, e
					}
					if value.Equal(cr.Plan.After.Files[p], s) {
						fullModeChange = false
					}
					break
				}
				receipt = value.String(m["previous"])
			}
		}
		if s.Hash != f.Hash || s.Executable != f.Executable || fullModeChange {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths, nil
}
func cloneCommitSnapshot(s WorkspaceSnapshot) WorkspaceSnapshot {
	raw, _ := json.Marshal(s)
	var out WorkspaceSnapshot
	_ = json.Unmarshal(raw, &out)
	return out
}
func validateCommitGroups(paths []string, groups []CommitGroup, p CommitRules) error {
	if e := p.Validate(); e != nil {
		return e
	}
	if len(groups) == 0 || len(groups) > 128 {
		return errors.New("bounded nonempty commit groups required")
	}
	if p.Grouping == "single" && len(groups) != 1 {
		return errors.New("configured single grouping violated")
	}
	remaining := map[string]bool{}
	for _, path := range paths {
		remaining[path] = true
	}
	for _, g := range groups {
		if len(g.Paths) == 0 || p.Grouping == "one-per-path" && len(g.Paths) != 1 {
			return errors.New("configured grouping violated")
		}
		if e := p.Message(g.Message); e != nil {
			return e
		}
		for _, path := range g.Paths {
			if !remaining[path] {
				return errors.New("commit groups must cover each accepted owned change exactly once")
			}
			delete(remaining, path)
		}
	}
	if len(remaining) != 0 {
		return errors.New("commit grouping omits owned changes")
	}
	return nil
}
func (w *Workspace) checkPriorCommit(r workspaceRecord) error {
	if r.Commit != "" {
		old, e := w.loadCommit(r.Commit)
		if e != nil {
			return e
		}
		if old.State != "applied" && old.State != "not-applied" {
			return errors.New("prior commit effect requires reconciliation")
		}
	}
	return nil
}
func (w *Workspace) PlanCommits(ctx context.Context, scope CommitScope, groups []CommitGroup, gate CommitGate) (CommitPlan, error) {
	var p CommitPlan
	if gate == nil || !value.Text(scope.Task) || !workspaceDigest.MatchString(scope.Governing) || !oid.MatchString(scope.Base) {
		return p, errors.New("commit preparation needs original task, base, governing proof and current gate")
	}
	before, paths, e := w.CommitChanges(ctx)
	if e != nil {
		return p, e
	}
	if len(paths) == 0 {
		return p, errors.New("no accepted owned changes to commit")
	}
	if e = validateCommitGroups(paths, groups, scope.Rules); e != nil {
		return p, e
	}
	unlock, e := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if e != nil {
		return p, e
	}
	defer unlock()
	r, e := w.load()
	if e != nil {
		return p, e
	}
	if !value.Equal(r.Expected, &before) {
		return p, errors.New("workspace moved during commit planning")
	}
	if e = w.checkPriorCommit(r); e != nil {
		return p, e
	}
	if _, e = workspaceGit(ctx, r.Directory, "merge-base", "--is-ancestor", scope.Base, before.Head); e != nil {
		return p, e
	}
	index := filepath.Join(r.GitDirectory, "index")
	raw, mode, e := readCommitIndex(index)
	if e != nil {
		return p, e
	}
	ih, e := w.retainCommitIndex(raw)
	if e != nil {
		return p, e
	}
	p = CommitPlan{PolicyProof: scope.PolicyProof, Implementation: scope.Implementation, Assessment: scope.Assessment, AssessmentCompletion: scope.AssessmentCompletion, Version: 1, Task: scope.Task, Base: scope.Base, Governing: scope.Governing, Rules: scope.Rules, Before: before, Paths: paths, ReceiptPaths: paths, Groups: groups, Commits: []string{}, ReceiptBefore: r.Receipt, IndexBefore: ih, IndexMode: uint32(mode)}
	p.Parents, e = integrationParents(r.Directory, func() []IntegrationChange {
		out := []IntegrationChange{}
		for _, path := range paths {
			out = append(out, IntegrationChange{Path: path})
		}
		return out
	}())
	if e != nil {
		return p, e
	}
	if e = gate(ctx, p, "stage"); e != nil {
		return p, e
	}
	// Only private object/index preparation occurs before durable ref intent.
	temp, e := os.MkdirTemp(w.root, "commit-plan-")
	if e != nil {
		return p, e
	}
	defer os.RemoveAll(temp)
	private := filepath.Join(temp, "owned-index")
	allFiles, e := commitOwnedFiles(ctx, r.Directory, before, paths)
	if e != nil {
		return p, e
	}
	parent := before.Head
	for _, g := range groups {
		files := map[string]IntegrationFile{}
		for _, path := range g.Paths {
			files[path] = allFiles[path]
		}
		tree, e := integrationIndexTree(ctx, r.Directory, private, parent, files)
		if e != nil {
			return p, e
		}
		if e = gate(ctx, p, "commit"); e != nil {
			return p, e
		}
		commit, e := controllerGit(ctx, r.Directory, "", []byte(g.Message), "commit-tree", tree, "-p", parent)
		if e != nil {
			return p, e
		}
		parent = strings.TrimSpace(string(commit))
		if !oid.MatchString(parent) {
			return p, errors.New("invalid prepared commit")
		}
		p.Commits = append(p.Commits, parent)
		p.Tree = tree
	}
	validated, e := ValidateCommitSeries(ctx, r.Directory, p.Base, parent, p.Rules)
	if e != nil {
		return p, e
	}
	p.SeriesFingerprint = value.String(validated["fingerprint"])
	// Copy the real index and update only owned entries. Foreign index flags and
	// blobs remain from the original, never from HEAD or the working directory.
	postIndex := filepath.Join(temp, "post-index")
	if e = os.WriteFile(postIndex, raw, 0600); e != nil {
		return p, e
	}
	var input bytes.Buffer
	for _, path := range paths {
		f := allFiles[path]
		if f.Blob == "" {
			fmt.Fprintf(&input, "0 %s\t%s%c", strings.Repeat("0", len(before.Head)), path, 0)
		} else {
			fmt.Fprintf(&input, "%s %s\t%s%c", f.Mode, f.Blob, path, 0)
		}
	}
	if _, e = controllerGit(ctx, r.Directory, postIndex, input.Bytes(), "update-index", "-z", "--index-info"); e != nil {
		return p, e
	}
	postRaw, _, e := readCommitIndex(postIndex)
	if e != nil {
		return p, e
	}
	p.IndexAfter, e = w.retainCommitIndex(postRaw)
	if e != nil {
		return p, e
	}
	after := cloneCommitSnapshot(before)
	after.Head = parent
	for _, path := range paths {
		f := allFiles[path]
		s := after.Files[path]
		if f.Blob == "" {
			delete(after.Files, path)
		} else {
			s.Index = []string{"H " + f.Mode + " " + f.Blob + " 0"}
			after.Files[path] = s
		}
		delete(after.Staged, path)
	}
	p.After = after
	current, e := inspectWorkspaceWithModes(ctx, r.Directory, &before)
	if e != nil || !value.Equal(current, before) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return p, errors.New("commit preparation inputs changed")
	}
	p.ID = value.MustDigest(p)
	if e = w.saveCommit(commitRecord{1, p, "prepared"}); e != nil {
		return p, e
	}
	r.Commit = p.ID
	if e = storage.Write(filepath.Join(w.root, "workspace.json"), r); e != nil {
		return p, e
	}
	if scope.PlanningFault != nil {
		if e = scope.PlanningFault("after-plan-pointer", p); e != nil {
			return p, e
		}
	}
	return p, nil
}

func (w *Workspace) RetainedCommits(id string) (CommitPlan, string, error) {
	r, e := w.loadCommit(id)
	return r.Plan, r.State, e
}
func (w *Workspace) ApplyCommits(ctx context.Context, id string, gate CommitGate, fault func(string) error) (CommitPlan, error) {
	p, state, e := w.RetainedCommits(id)
	if e != nil {
		return p, e
	}
	if state == "applied" {
		return p, nil
	}
	if state != "prepared" && state != "not-applied" {
		return p, errors.New("commit effect needs read-only reconciliation; no replay")
	}
	if gate == nil {
		return p, errors.New("current commit gate required")
	}
	r, e := w.load()
	if e != nil {
		return p, e
	}
	release, e := LockSourceEdits(ctx, filepath.Dir(filepath.Dir(w.root)), r.Directory, p.Paths)
	if e != nil {
		return p, e
	}
	defer release()
	unlock, e := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if e != nil {
		return p, e
	}
	defer unlock()
	r, e = w.load()
	if e != nil {
		return p, e
	}
	record, e := w.loadCommit(id)
	if e != nil {
		return p, e
	}
	if record.State != "prepared" && record.State != "not-applied" {
		return p, errors.New("commit state changed")
	}
	if r.Commit != id || !value.Equal(r.Expected, &p.Before) || r.Receipt != p.ReceiptBefore || r.Base != p.Before.Head {
		return p, errors.New("commit ownership/head moved")
	}
	if e = w.verifyIdentity(ctx, r); e != nil {
		return p, e
	}
	if e = w.checkSourceOwnership(ctx, r, p.Paths); e != nil {
		return p, e
	}
	before, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
	if e != nil || !value.Equal(before, p.Before) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return p, errors.New("commit preimage/parents changed")
	}
	indexPath := filepath.Join(r.GitDirectory, "index")
	raw, mode, e := readCommitIndex(indexPath)
	if e != nil || value.Hash(raw) != p.IndexBefore || uint32(mode) != p.IndexMode {
		return p, errors.New("commit index bytes or mode changed")
	}
	currentSeries, e := ValidateCommitSeries(ctx, r.Directory, p.Base, p.After.Head, p.Rules)
	if e != nil {
		return p, e
	}
	if value.String(currentSeries["fingerprint"]) != p.SeriesFingerprint {
		return p, errors.New("prepared series semantics/configuration changed")
	}
	tree, e := Resolve(ctx, r.Directory, p.After.Head, "tree")
	if e != nil || tree != p.Tree {
		return p, errors.New("prepared commit object changed")
	}
	if e = verifyPreparedRewrite(ctx, r.Directory, p); e != nil {
		return p, e
	}
	if e = gate(ctx, p, "stage"); e != nil {
		return p, e
	}
	if e = gate(ctx, p, "commit"); e != nil {
		return p, e
	}
	// The native index lock prevents cooperating Git writers between the final
	// observation and index installation. Ref mutation is independently exact CAS.
	post, _, e := readCommitIndex(w.commitIndexPath(p.IndexAfter))
	if e != nil || value.Hash(post) != p.IndexAfter {
		return p, errors.New("missing original prepared index")
	}
	lock, e := w.createCommitIndexLock(indexPath, p, post, fault)
	if e != nil {
		return p, e
	}
	defer func() {
		_ = cleanupCommitIndexLock(lock, indexPath, p)
		_ = lock.Close()
	}()
	if fault != nil {
		if e = fault("after-lock"); e != nil {
			return p, e
		}
	}
	record.State = "applying"
	if e = w.saveCommit(record); e != nil {
		return p, e
	}
	if fault != nil {
		if e = fault("before-ref"); e != nil {
			return p, e
		}
	}
	raw, _, e = readCommitIndex(indexPath)
	if e != nil || value.Hash(raw) != p.IndexBefore {
		return p, errors.New("index changed after intent")
	}
	if e = verifyIntegrationParents(r.Directory, p.Parents); e != nil {
		return p, e
	}
	if e = gate(ctx, p, "commit"); e != nil {
		return p, e
	}
	current, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
	if e != nil || !value.Equal(current, p.Before) {
		return p, errors.New("commit source changed immediately before ref effect")
	}
	if e = verifyCommitIndexLock(lock, indexPath, p); e != nil {
		return p, e
	}
	if _, e = controllerGit(ctx, r.Directory, "", nil, "update-ref", "-m", "dk-workflows commit "+p.ID, p.Before.Ref, p.After.Head, p.Before.Head); e != nil {
		return p, e
	}
	if fault != nil {
		if e = fault("after-ref"); e != nil {
			return p, e
		}
	}
	if e = verifyCommitIndexLock(lock, indexPath, p); e != nil {
		return p, e
	}
	if e = os.Rename(indexPath+".lock", indexPath); e != nil {
		return p, e
	}
	if fault != nil {
		if e = fault("after-index"); e != nil {
			return p, e
		}
	}
	after, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.After)
	if e != nil || !value.Equal(after, p.After) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return p, errors.New("commit postimage uncertain")
	}
	if e = w.acceptCommits(ctx, &r, record); e != nil {
		return p, e
	}
	if fault != nil {
		if e = fault("after-receipt"); e != nil {
			return p, e
		}
	}
	record.State = "applied"
	e = w.saveCommit(record)
	return p, e
}
func (w *Workspace) acceptCommits(ctx context.Context, r *workspaceRecord, record commitRecord) error {
	p := record.Plan
	if value.Equal(r.Expected, &p.After) && r.Base == p.After.Head {
		return nil
	}
	if !value.Equal(r.Expected, &p.Before) || r.Receipt != p.ReceiptBefore {
		return errors.New("commit receipt lost original ownership")
	}
	receipt := value.Map{"schema": 1, "before": value.MustDigest(p.Before), "after": value.MustDigest(p.After), "paths": p.ReceiptPaths, "previous": r.Receipt, "commit_preparation": p.ID}
	id, e := w.saveEvidence("receipts", receipt)
	if e != nil {
		return e
	}
	r.Expected = &p.After
	r.Base = p.After.Head
	r.Receipt = id
	r.ForeignPending = false
	return storage.Write(filepath.Join(w.root, "workspace.json"), *r)
}

// ReconcileCommits never changes source refs, index bytes or working files. It
// may fill missing private recovery refs for an exact known prepared preimage,
// or retire a proven dead controller lock after an exact pre/postimage. Mixed
// effects and changed or unknown recovery proof remain restrictive.
func (w *Workspace) ReconcileCommits(ctx context.Context) (CommitPlan, string, error) {
	var p CommitPlan
	unlock, e := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if e != nil {
		return p, "", e
	}
	defer unlock()
	r, e := w.load()
	if e != nil {
		return p, "", e
	}
	if r.Commit == "" {
		return p, "none", nil
	}
	record, e := w.loadCommit(r.Commit)
	if e != nil {
		return p, "", e
	}
	p = record.Plan
	if record.State == "prepared" || record.State == "not-applied" {
		if e = w.recoverRewritePreparation(ctx, r, p); e != nil {
			return p, "uncertain", e
		}
	}
	if record.State == "applied" || record.State == "prepared" || record.State == "not-applied" {
		if _, err := os.Lstat(commitIndexOwner(filepath.Join(r.GitDirectory, "index"), p.ID)); errors.Is(err, os.ErrNotExist) {
			return p, record.State, nil
		} else if err != nil {
			return p, "uncertain", err
		}
	}
	if e = w.verifyIdentity(ctx, r); e != nil {
		return p, "uncertain", e
	}
	raw, mode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
	if e != nil {
		return p, "uncertain", e
	}
	if verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return p, "uncertain", errors.New("commit physical parent identities changed")
	}
	after, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.After)
	if e == nil && value.Equal(after, p.After) && value.Hash(raw) == p.IndexAfter && uint32(mode) == p.IndexMode {
		if err := verifyPreparedRewrite(ctx, r.Directory, p); err != nil {
			return p, "uncertain", err
		}
		tree, err := Resolve(ctx, r.Directory, p.After.Head, "tree")
		if err != nil || tree != p.Tree {
			return p, "uncertain", errors.New("commit object/tree proof lost")
		}
		series, err := ValidateCommitSeries(ctx, r.Directory, p.Base, p.After.Head, p.Rules)
		if err != nil {
			return p, "uncertain", err
		}
		if series["fingerprint"] != p.SeriesFingerprint {
			return p, "uncertain", errors.New("recovered commit series/configuration changed")
		}
		// A receipt can become durable before the final applied record.
		if record.State != "applying" && record.State != "applied" {
			record.State = "applying"
			if e = w.saveCommit(record); e != nil {
				return p, "uncertain", e
			}
		}
		if e = w.acceptCommits(ctx, &r, record); e != nil {
			return p, "uncertain", e
		}
		record.State = "applied"
	} else {
		// A previous attempt may already have written the receipt. Never
		// invalidate its provenance when the checkout changes afterwards.
		if r.Receipt != p.ReceiptBefore {
			return p, "uncertain", errors.New("commit workspace changed after ownership advanced")
		}
		before, err := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
		if err == nil && value.Equal(before, p.Before) && value.Hash(raw) == p.IndexBefore && uint32(mode) == p.IndexMode && r.Base == p.Before.Head {
			record.State = "not-applied"
		} else {
			record.State = "uncertain"
		}
	}
	if record.State != "uncertain" {
		if e = w.retireCommitIndexLock(ctx, filepath.Join(r.GitDirectory, "index"), p); e != nil {
			return p, "uncertain", e
		}
	}
	if e = w.saveCommit(record); e != nil {
		return p, record.State, e
	}
	if record.State == "uncertain" {
		return p, record.State, errors.New("commit ref/index/working outcome uncertain; original intent retained without replay")
	}
	return p, record.State, nil
}

// CommitBase retains the original workspace baseline across successful commits.
// Associated PR controllers supply their observed target instead.
func (w *Workspace) CommitBase() (string, error) {
	r, e := w.load()
	if e != nil {
		return "", e
	}
	if r.SeriesBase != "" {
		if !oid.MatchString(r.SeriesBase) {
			return "", errors.New("invalid retained series base")
		}
		return r.SeriesBase, nil
	}
	base := r.Base
	for receipt := r.Receipt; receipt != ""; {
		m, e := w.readEvidence("receipts", receipt)
		if e != nil {
			return "", e
		}
		if id := value.String(m["integration"]); id != "" {
			ir, e := w.loadIntegration(id)
			if e != nil {
				return "", e
			}
			base = ir.Plan.Ours
		}
		receipt = value.String(m["previous"])
	}
	return base, nil
}

func commitOwnedFiles(ctx context.Context, directory string, before WorkspaceSnapshot, paths []string) (map[string]IntegrationFile, error) {
	files := map[string]IntegrationFile{}
	for _, path := range paths {
		s := before.Files[path]
		if s.Kind == "missing" || s.Kind == "" {
			files[path] = IntegrationFile{}
			continue
		}
		data, mode, e := storage.ReadRegular(filepath.Join(directory, path), 64<<20)
		if e != nil {
			return nil, e
		}
		if value.Hash(data) != s.Hash || (mode&0100 != 0) != s.Executable || s.Mode != nil && uint32(mode) != *s.Mode {
			return nil, errors.New("owned bytes or full mode changed before staging")
		}
		blob, e := controllerGit(ctx, directory, "", data, "hash-object", "-w", "--stdin")
		if e != nil {
			return nil, e
		}
		m := "100644"
		if s.Executable {
			m = "100755"
		}
		files[path] = IntegrationFile{m, strings.TrimSpace(string(blob))}
	}
	return files, nil
}

// ChangedSources reads only owned regular postimages whose contents changed
// relative to the candidate's original commit. Mode changes alone do not count.
func ChangedSources(ctx context.Context, dir string, before WorkspaceSnapshot, paths []string, visit func(string, []byte)) error {
	tree, err := integrationTree(ctx, dir, before.Head)
	if err != nil {
		return err
	}
	for _, name := range paths {
		if !safeWorkspacePath(name) {
			return errors.New("invalid candidate path")
		}
		state := before.Files[name]
		if state.Kind != "file" {
			continue
		}
		old, err := integrationFileState(ctx, dir, tree[name])
		if err != nil {
			return err
		}
		if old.Hash == state.Hash {
			continue
		}
		path := filepath.Join(dir, name)
		actual, err := filepath.EvalSymlinks(path)
		if err != nil || actual != path {
			return errors.New("ambiguous candidate source")
		}
		data, _, err := storage.ReadRegular(path, 8<<20)
		if err != nil || value.Hash(data) != state.Hash {
			return errors.New("candidate source changed since review")
		}
		visit(name, data)
	}
	return nil
}
