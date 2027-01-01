package gitstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type RewriteChange struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    uint32 `json:"mode"`
	Delete  bool   `json:"delete"`
}
type RewriteGroup struct {
	Sources []string        `json:"sources"`
	Changes []RewriteChange `json:"changes"`
	Message string          `json:"message"`
}

// PlanRewrite applies a bounded complete-series split/group proposal off-index.
// source is the original commit action-answer digest. The runtime also retains
// each independently scoped boundary answer in scope.RewriteSources and checks
// them before preparation and the exact ref update.
func (w *Workspace) PlanRewrite(ctx context.Context, scope CommitScope, groups []RewriteGroup, source string, gate CommitGate) (CommitPlan, error) {
	var p CommitPlan
	if gate == nil || !workspaceDigest.MatchString(source) || !workspaceDigest.MatchString(scope.Governing) || !value.Text(scope.Task) {
		return p, errors.New("separate sourced scoped rewrite authorization required")
	}
	if e := scope.Rules.Validate(); e != nil {
		return p, e
	}
	if len(groups) == 0 || len(groups) > 128 || scope.Rules.Grouping == "single" && len(groups) != 1 {
		return p, errors.New("rewrite violates configured grouping")
	}
	before, e := w.checkedSnapshot(ctx, "staging")
	if e != nil {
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
		return p, errors.New("rewrite ownership moved")
	}
	if e = w.checkPriorCommit(r); e != nil {
		return p, e
	}
	ownedPaths, e := w.commitOwnedPaths(ctx, r, before)
	if e != nil {
		return p, e
	}
	original := value.Map{"base": scope.Base, "head": before.Head, "commits": []any{}}
	if scope.Base != before.Head {
		original, e = Series(ctx, r.Directory, scope.Base, before.Head)
		if e != nil {
			return p, e
		}
	} else {
		tree, e := Resolve(ctx, r.Directory, before.Head, "tree")
		if e != nil {
			return p, e
		}
		original["tree"] = tree
	}
	originals := map[string]value.Map{}
	allowed := map[string]bool{}
	for _, raw := range value.List(original["commits"]) {
		c := value.Obj(raw)
		parents := value.List(c["parents"])
		if len(parents) != 1 {
			return p, errors.New("merge rewrite topology is unsupported; original history preserved")
		}
		originals[value.String(c["commit"])] = c
		changes, e := IntegrationCommitChanges(ctx, r.Directory, value.String(parents[0]), value.String(c["commit"]))
		if e != nil {
			return p, e
		}
		for _, c := range changes {
			allowed[c.Path] = true
		}
	}
	for _, path := range ownedPaths {
		allowed[path] = true
	}
	paths := map[string]bool{}
	for _, path := range ownedPaths {
		paths[path] = true
	}
	totalBytes := 0
	for _, g := range groups {
		if len(g.Sources) == 0 {
			return p, errors.New("rewrite group lacks original author mapping")
		}
		if e = scope.Rules.Message(g.Message); e != nil {
			return p, e
		}
		if scope.Rules.Grouping == "one-per-path" && len(g.Changes) != 1 {
			return p, errors.New("rewrite violates per-path grouping")
		}
		for _, s := range g.Sources {
			if originals[s] == nil && !(s == "accepted-owned" && len(ownedPaths) > 0) {
				return p, errors.New("rewrite references foreign series identity")
			}
		}
		for _, c := range g.Changes {
			totalBytes += len(c.Content)
			if !safeWorkspacePath(c.Path) || !allowed[c.Path] || len(c.Content) > 8<<20 || totalBytes > 32<<20 || (!c.Delete && c.Mode != 0644 && c.Mode != 0755) || c.Delete && (c.Content != "" || c.Mode != 0) {
				return p, errors.New("rewrite expands source scope or exceeds bounded ordinary resources")
			}
			paths[c.Path] = true
		}
	}
	encoded, e := value.Canonical(groups)
	if e != nil {
		return p, e
	}
	if len(encoded) >= commitRecordLimit {
		return p, errors.New("encoded rewrite proposal exceeds retained record limit")
	}
	pathList := []string{}
	for path := range paths {
		pathList = append(pathList, path)
	}
	sort.Strings(pathList)
	if e = w.checkSourceOwnership(ctx, r, pathList); e != nil {
		return p, e
	}
	raw, mode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
	if e != nil {
		return p, e
	}
	hash, e := w.retainCommitIndex(raw)
	if e != nil {
		return p, e
	}
	receiptPaths := []string{}
	ownedSet := map[string]bool{}
	for _, path := range r.Owned {
		ownedSet[path] = true
	}
	for _, path := range pathList {
		if ownedSet[path] {
			receiptPaths = append(receiptPaths, path)
		}
	}
	p = CommitPlan{RewritePasses: scope.RewritePasses, PolicyProof: scope.PolicyProof, Implementation: scope.Implementation, ReceiptPaths: receiptPaths, OriginalHead: before.Head, Assessment: scope.Assessment, AssessmentCompletion: scope.AssessmentCompletion, Version: 1, Task: scope.Task, Base: scope.Base, Governing: scope.Governing, Rules: scope.Rules, Before: before, After: cloneCommitSnapshot(before), Paths: pathList, Groups: []CommitGroup{}, Commits: []string{}, Tree: value.String(original["tree"]), ReceiptBefore: r.Receipt, IndexBefore: hash, IndexAfter: hash, IndexMode: uint32(mode), RewriteSources: scope.RewriteSources, PublishedHead: scope.PublishedHead, PullRequest: scope.PullRequest, RewriteSource: source, RewriteGroups: groups, Mapping: []RewriteMapping{}}
	effects := []IntegrationChange{}
	for _, path := range pathList {
		effects = append(effects, IntegrationChange{Path: path})
	}
	p.Parents, e = integrationParents(r.Directory, effects)
	if e != nil {
		return p, e
	}
	if e = gate(ctx, p, "stage"); e != nil {
		return p, e
	}
	if e = gate(ctx, p, "commit"); e != nil {
		return p, e
	}
	temp, e := os.MkdirTemp(w.root, "rewrite-plan-")
	if e != nil {
		return p, e
	}
	defer os.RemoveAll(temp)
	index := filepath.Join(temp, "index")
	ownedFiles, e := commitOwnedFiles(ctx, r.Directory, before, ownedPaths)
	if e != nil {
		return p, e
	}
	sourceOID := ""
	if len(ownedPaths) > 0 {
		intended, e := integrationIndexTree(ctx, r.Directory, index, before.Head, ownedFiles)
		if e != nil {
			return p, e
		}
		p.Tree = intended
		sourceMessage := ""
		for _, g := range groups {
			for _, source := range g.Sources {
				if source == "accepted-owned" {
					sourceMessage = g.Message
					break
				}
			}
		}
		if sourceMessage == "" {
			return p, errors.New("rewrite omitted accepted owned source mapping")
		}
		sourceOID, e = tasks.ControllerCommitTree(ctx, r.Directory, intended, before.Head, sourceMessage, value.Map{"name": "dk-workflows integration", "email": "integration@dk-workflows.invalid", "date": time.Now().UTC().Format(time.RFC3339)})
		if e != nil {
			return p, e
		}
		p.OriginalHead = sourceOID
		original, e = Series(ctx, r.Directory, scope.Base, sourceOID)
		if e != nil {
			return p, e
		}
		for _, raw := range value.List(original["commits"]) {
			c := value.Obj(raw)
			originals[value.String(c["commit"])] = c
		}
		originals["accepted-owned"] = originals[sourceOID]
	}
	parent := scope.Base
	for _, g := range groups {
		files := map[string]IntegrationFile{}
		seen := map[string]bool{}
		for _, c := range g.Changes {
			if seen[c.Path] {
				return p, errors.New("duplicate rewrite step path")
			}
			seen[c.Path] = true
			if c.Delete {
				files[c.Path] = IntegrationFile{}
				continue
			}
			blob, e := controllerGit(ctx, r.Directory, "", []byte(c.Content), "hash-object", "-w", "--stdin")
			if e != nil {
				return p, e
			}
			mode := "100644"
			if c.Mode == 0755 {
				mode = "100755"
			}
			files[c.Path] = IntegrationFile{mode, strings.TrimSpace(string(blob))}
		}
		tree, e := integrationIndexTree(ctx, r.Directory, index, parent, files)
		if e != nil {
			return p, e
		}
		author := value.Obj(originals[g.Sources[0]]["author"])
		for _, source := range g.Sources {
			if !value.Equal(originals[source]["author"], author) {
				return p, errors.New("grouping cannot merge different authors")
			}
		}
		commit, e := tasks.ControllerCommitTree(ctx, r.Directory, tree, parent, g.Message, author)
		if e != nil {
			return p, e
		}
		parent = commit
		p.Commits = append(p.Commits, commit)
		sources := append([]string{}, g.Sources...)
		for i, s := range sources {
			if s == "accepted-owned" {
				sources[i] = sourceOID
			}
		}
		p.Mapping = append(p.Mapping, RewriteMapping{commit, sources})
	}
	candidate, e := ValidateCommitSeries(ctx, r.Directory, p.Base, parent, p.Rules)
	if e != nil {
		return p, e
	}
	// Compare native trailer interpretation and the original trailer bytes
	// for every source only after Git has read both complete series.
	if e = VerifyMappedRewrite(original, candidate, p.Mapping); e != nil {
		return p, e
	}
	p.SeriesFingerprint = value.String(candidate["fingerprint"])
	p.OriginalFingerprint = value.String(original["fingerprint"])
	p.After.Head = parent
	if len(ownedPaths) > 0 {
		postIndex := filepath.Join(temp, "post-index")
		if e = os.WriteFile(postIndex, raw, 0600); e != nil {
			return p, e
		}
		var input bytes.Buffer
		for _, path := range ownedPaths {
			file := ownedFiles[path]
			if file.Blob == "" {
				fmt.Fprintf(&input, "0 %s\t%s%c", strings.Repeat("0", len(before.Head)), path, 0)
			} else {
				fmt.Fprintf(&input, "%s %s\t%s%c", file.Mode, file.Blob, path, 0)
			}
			state := p.After.Files[path]
			if file.Blob == "" {
				delete(p.After.Files, path)
			} else {
				state.Index = []string{"H " + file.Mode + " " + file.Blob + " 0"}
				p.After.Files[path] = state
			}
			delete(p.After.Staged, path)
		}
		if _, e = controllerGit(ctx, r.Directory, postIndex, input.Bytes(), "update-index", "-z", "--index-info"); e != nil {
			return p, e
		}
		post, _, e := readCommitIndex(postIndex)
		if e != nil {
			return p, e
		}
		p.IndexAfter, e = w.retainCommitIndex(post)
		if e != nil {
			return p, e
		}
	}
	current, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
	if e != nil || !value.Equal(current, p.Before) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return p, errors.New("rewrite source changed during preparation")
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
	if e = installRewriteRecoveryRefs(ctx, r.Directory, p, scope.PlanningFault); e != nil {
		return p, e
	}
	return p, nil
}
func verifyPreparedRewrite(ctx context.Context, directory string, p CommitPlan) error {
	if p.RewriteSource == "" {
		return nil
	}
	if !workspaceDigest.MatchString(p.RewriteSource) {
		return errors.New("rewrite lost separate authority")
	}
	for suffix, expected := range map[string]string{"before": p.OriginalHead, "after": p.After.Head} {
		actual, e := Resolve(ctx, directory, "refs/dk-workflows/commit-preparation/"+p.ID+"/"+suffix, "commit")
		if e != nil || actual != expected {
			return errors.New("rewrite original/candidate recovery ref unavailable or changed")
		}
	}
	return verifyRewriteObjects(ctx, directory, p)
}
func verifyRewriteObjects(ctx context.Context, directory string, p CommitPlan) error {
	original, e := Series(ctx, directory, p.Base, p.OriginalHead)
	if e != nil {
		return e
	}
	candidate, e := Series(ctx, directory, p.Base, p.After.Head)
	if e != nil {
		return e
	}
	if original["fingerprint"] != p.OriginalFingerprint || candidate["fingerprint"] != p.SeriesFingerprint {
		return errors.New("rewrite original/candidate trailer interpretation changed")
	}
	return VerifyMappedRewrite(original, candidate, p.Mapping)
}

// VerifyPreparedCommit revalidates the physical series and its original mapping
// when a retained completed preparation is consumed by a later controller.
func VerifyPreparedCommit(ctx context.Context, directory string, p CommitPlan) error {
	series, e := ValidateCommitSeries(ctx, directory, p.Base, p.After.Head, p.Rules)
	if e != nil {
		return e
	}
	if series["fingerprint"] != p.SeriesFingerprint || series["tree"] != p.Tree {
		return errors.New("retained prepared commit series changed")
	}
	return verifyPreparedRewrite(ctx, directory, p)
}

// PublishedRewrite finds an accepted, physically proven replacement of the
// exact observed PR head. A different external head is never covered. Receipt
// traversal keeps this fact available after later owned append commits.
func (w *Workspace) PublishedRewrite(ctx context.Context, pr, published, target, head string) (CommitPlan, bool, error) {
	var empty CommitPlan
	r, e := w.load()
	if e != nil {
		return empty, false, e
	}
	for receipt := r.Receipt; receipt != ""; {
		m, err := w.readEvidence("receipts", receipt)
		if err != nil {
			return empty, false, err
		}
		if id := value.String(m["commit_preparation"]); id != "" {
			cr, err := w.loadCommit(id)
			if err != nil {
				return empty, false, err
			}
			p := cr.Plan
			if cr.State == "applied" && p.RewriteSource != "" && p.PullRequest == pr && p.PublishedHead == published && p.Base == target {
				if _, err = controllerGit(ctx, r.Directory, "", nil, "merge-base", "--is-ancestor", published, p.Before.Head); err != nil {
					return empty, false, errors.New("published rewrite lost original remote ancestry")
				}
				if _, err = controllerGit(ctx, r.Directory, "", nil, "merge-base", "--is-ancestor", p.After.Head, head); err == nil {
					if err = VerifyPreparedCommit(ctx, r.Directory, p); err != nil {
						return empty, false, err
					}
					return p, true, nil
				}
			}
		}
		receipt = value.String(m["previous"])
	}
	return empty, false, nil
}
