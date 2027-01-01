package publication

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
	"testing"
)

type publisher struct {
	sends    int
	fail     bool
	observed bool
	ready    bool
}

func (p *publisher) Check(context.Context, value.Map, bool) error {
	if !p.ready {
		return errors.New("not ready")
	}
	return nil
}
func (p *publisher) Send(context.Context, value.Map) (any, error) {
	p.sends++
	if p.fail {
		return nil, errors.New("uncertain network result")
	}
	p.observed = true
	return value.Map{"id": 1}, nil
}
func (p *publisher) Observe(context.Context, value.Map) (any, error) {
	if !p.observed {
		return nil, errors.New("no conclusive receipt")
	}
	return value.Map{"id": 1}, nil
}
func journal(t *testing.T) Journal {
	root := t.TempDir()
	j, e := New(storage.Locations{Home: root, Env: func(s string) string { return filepath.Join(root, s) }}, "")
	if e != nil {
		t.Fatal(e)
	}
	return j
}
func TestUncertainPublicationNeverResends(t *testing.T) {
	t.Parallel()
	j := journal(t)
	m, e := j.Prepare(context.Background(), "edit-pr", "https://github.com/o/r/pull/1", value.Map{"head": "head"}, value.Map{"edit_pr": true})
	if e != nil {
		t.Fatal(e)
	}
	path := value.String(m["operation"])
	p := &publisher{fail: true, ready: true}
	if _, e = j.Execute(context.Background(), path, p, false); e == nil {
		t.Fatal("lost uncertain result")
	}
	reopened := Journal{Root: j.Root}
	if _, e = reopened.Execute(context.Background(), path, p, false); e == nil {
		t.Fatal("absence manufactured success")
	}
	if p.sends != 1 {
		t.Fatal("resent uncertain publication")
	}
	p.observed = true
	if _, e = reopened.Execute(context.Background(), path, p, true); e != nil {
		t.Fatal(e)
	}
	if p.sends != 1 {
		t.Fatal("reconcile sent mutation")
	}
}
func TestReadinessFailurePreservesReceipt(t *testing.T) {
	t.Parallel()
	j := journal(t)
	m, e := j.Prepare(context.Background(), "edit-pr", "target", value.Map{}, value.Map{})
	if e != nil {
		t.Fatal(e)
	}
	path := value.String(m["operation"])
	p := &publisher{ready: true}
	if _, e = j.Execute(context.Background(), path, p, false); e != nil {
		t.Fatal(e)
	}
	p.ready = false
	if _, e = j.Execute(context.Background(), path, p, true); e == nil {
		t.Fatal("ignored current readiness")
	}
	saved, e := j.Load(path)
	if e != nil || saved["status"] != "verified" || saved["receipt"] == nil {
		t.Fatal(saved, e)
	}
	if p.sends != 1 {
		t.Fatal("repeated verified mutation")
	}
}

func TestReconcileNeverMarksUnsentPreparationAsPublished(t *testing.T) {
	t.Parallel()
	j := journal(t)
	ctx := context.Background()
	m, err := j.Prepare(ctx, "edit-pr", "target", value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	p := &publisher{ready: true, observed: true}
	if _, err = j.Execute(ctx, value.String(m["operation"]), p, true); err == nil {
		t.Fatal("unsent operation accepted as dispatched")
	}
	retained, err := j.Load(value.String(m["operation"]))
	if err != nil || retained["status"] != "prepared" || p.sends != 0 {
		t.Fatal(retained, err, p.sends)
	}
}

func TestOperationOwnership(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	if err := os.Mkdir(filepath.Join(loc.Home, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(loc, ""); err == nil {
		t.Fatal("operations in unrelated checkout")
	}
	j := journal(t)
	op, err := j.Prepare(t.Context(), "action", "repo", value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
	if _, err = j.Load(path); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if _, err = j.owned(outside); err == nil {
		t.Fatal("foreign path")
	}
	foreign := filepath.Join(j.Root, value.MustDigest("foreign"))
	if err = os.Symlink(outside, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Prepare(t.Context(), "action", "foreign", value.Map{}, value.Map{}); err == nil {
		t.Fatal("redirected scope")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestRetainedOperationContext(t *testing.T) {
	t.Parallel()
	j := journal(t)
	op, err := j.Prepare(t.Context(), "edit-pr", "https://github.com/o/r/pull/1", value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	if _, err = j.LoadFor(path, "edit-pr", "https://github.com/O/R/pull/1/"); err != nil {
		t.Fatal(err)
	}
	if _, err = j.LoadFor(path, "request-review", ""); err == nil {
		t.Fatal("changed kind")
	}
	if _, err = j.LoadFor(path, "", "https://github.com/o/r/pull/2"); err == nil {
		t.Fatal("changed PR")
	}
}
