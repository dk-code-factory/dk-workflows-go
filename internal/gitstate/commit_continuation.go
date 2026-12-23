package gitstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func sourceSnapshotIndex(s WorkspaceSnapshot) value.Map {
	entries := value.Map{}
	for path, f := range s.Files {
		if len(f.Index) > 0 {
			entries[path] = f.Index
		}
	}
	return value.Map{"head": s.Head, "ref": s.Ref, "staged": s.Staged, "entries": entries}
}

// Rewind only an exact applied controller commit in the ownership receipt chain.
// Source bytes/modes are unchanged by committing; only proven index/history
// fields are projected for original implementation capture and refresh admission.
func (w *Workspace) rewindSourceCommit(ctx context.Context, receipt, index value.Map) (value.Map, error) {
	record, e := w.loadCommit(value.String(receipt["commit_preparation"]))
	if e != nil {
		return nil, e
	}
	p := record.Plan
	if record.State != "applied" || receipt["before"] != value.MustDigest(p.Before) || receipt["after"] != value.MustDigest(p.After) || receipt["previous"] != p.ReceiptBefore || !value.Equal(receipt["paths"], p.ReceiptPaths) || !value.Equal(index, sourceSnapshotIndex(p.After)) {
		return nil, errors.New("source continuation commit receipt changed")
	}
	physical := func(s WorkspaceSnapshot) value.Map {
		files := value.Map{}
		for path, f := range s.Files {
			if f.Kind == "" || f.Kind == "missing" {
				continue
			}
			f.Index = nil
			files[path] = f
		}
		return files
	}
	if !value.Equal(physical(p.Before), physical(p.After)) {
		return nil, errors.New("commit continuation changed physical source postimage")
	}
	for _, hash := range []string{p.IndexBefore, p.IndexAfter} {
		raw, _, e := readCommitIndex(w.commitIndexPath(hash))
		if e != nil || value.Hash(raw) != hash {
			return nil, errors.New("commit continuation lost original index proof")
		}
	}
	if len(p.Assessment) > 0 || p.AssessmentCompletion != nil {
		if e = VerifyCommitAssessment(ctx, w.locations, p); e != nil {
			return nil, e
		}
	}
	if e = verifyPreparedRewrite(ctx, w.source, p); e != nil {
		return nil, e
	}
	series, e := ValidateCommitSeries(ctx, w.source, p.Base, p.After.Head, p.Rules)
	if e != nil {
		return nil, e
	}
	if series["fingerprint"] != p.SeriesFingerprint || series["tree"] != p.Tree {
		return nil, errors.New("commit continuation lost physical series")
	}
	return sourceSnapshotIndex(p.Before), nil
}

// A newly prepared generation must still prove the prior applied commit's
// reflog ownership after its pointer replaces that older generation's pointer.
func (w *Workspace) previousCommitOwner(r workspaceRecord) (string, error) {
	expected := value.MustDigest(r.Expected)
	for id, depth := r.Receipt, 0; id != ""; depth++ {
		if depth >= 100000 {
			return "", errors.New("commit ownership history exceeds bound")
		}
		receipt, e := w.readEvidence("receipts", id)
		if e != nil {
			return "", e
		}
		if receipt["after"] != expected {
			return "", errors.New("commit ownership receipt chain changed")
		}
		if key := value.String(receipt["commit_preparation"]); key != "" {
			cr, e := w.loadCommit(key)
			if e != nil {
				return "", e
			}
			p := cr.Plan
			if cr.State != "applied" || receipt["before"] != value.MustDigest(p.Before) || receipt["after"] != value.MustDigest(p.After) || receipt["previous"] != p.ReceiptBefore || !value.Equal(receipt["paths"], p.ReceiptPaths) {
				return "", errors.New("commit ownership lost applied original")
			}
			if p.After.Head == r.Base {
				return p.After.Head + "\x00dk-workflows commit " + p.ID, nil
			}
		}
		expected = value.String(receipt["before"])
		id = value.String(receipt["previous"])
	}
	return "", nil
}

// RetirePreparedCommits archives a superseded, wholly unapplied intent. The Go
// development controller separately proves changed semantic assignment; this
// boundary requires explicit retry and the exact original physical preimage.
func (w *Workspace) RetirePreparedCommits(ctx context.Context, id string) error {
	if !tasks.Continued(ctx).Retry {
		return errors.New("retiring commit intent requires explicit reassessment")
	}
	cr, e := w.loadCommit(id)
	if e != nil {
		return e
	}
	p := cr.Plan
	r, e := w.load()
	if e != nil {
		return e
	}
	release, e := LockSourceEdits(ctx, filepath.Dir(filepath.Dir(w.root)), r.Directory, p.Paths)
	if e != nil {
		return e
	}
	defer release()
	unlock, e := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if e != nil {
		return e
	}
	defer unlock()
	r, e = w.load()
	if e != nil {
		return e
	}
	cr, e = w.loadCommit(id)
	if e != nil {
		return e
	}
	if r.Commit != id || (cr.State != "prepared" && cr.State != "not-applied") || !value.Equal(r.Expected, &p.Before) || r.Receipt != p.ReceiptBefore || r.Base != p.Before.Head {
		return errors.New("superseded intent is not wholly unapplied")
	}
	if e = w.verifyIdentity(ctx, r); e != nil {
		return e
	}
	if e = w.checkSourceOwnership(ctx, r, p.Paths); e != nil {
		return e
	}
	actual, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
	if e != nil || !value.Equal(actual, p.Before) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return errors.New("superseded intent preimage changed")
	}
	index, mode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
	if e != nil || value.Hash(index) != p.IndexBefore || uint32(mode) != p.IndexMode {
		return errors.New("superseded intent original index changed")
	}
	for _, path := range []string{filepath.Join(r.GitDirectory, "index.lock"), commitIndexOwner(filepath.Join(r.GitDirectory, "index"), id)} {
		if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
			return errors.New("superseded intent has unresolved native lock")
		}
	}
	for _, hash := range []string{p.IndexBefore, p.IndexAfter} {
		raw, _, err := readCommitIndex(w.commitIndexPath(hash))
		if err != nil || value.Hash(raw) != hash {
			return errors.New("superseded intent lost original index proof")
		}
	}
	if e = VerifyPreparedCommit(ctx, r.Directory, p); e != nil {
		return e
	}
	if len(p.Assessment) > 0 || p.AssessmentCompletion != nil {
		if e = VerifyCommitAssessment(ctx, w.locations, p); e != nil {
			return e
		}
	}
	if len(r.RetiredCommits) >= 256 {
		return errors.New("retired commit history exceeds bound")
	}
	cr.State = "not-applied"
	if e = w.saveCommit(cr); e != nil {
		return e
	}
	r.RetiredCommits = append(r.RetiredCommits, id)
	r.Commit = ""
	return storage.Write(filepath.Join(w.root, "workspace.json"), r)
}
