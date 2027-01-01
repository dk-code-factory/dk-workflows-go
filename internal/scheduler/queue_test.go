package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func open(t *testing.T, loc storage.Locations) *Store {
	t.Helper()
	s, err := Open(t.Context(), loc, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
func spec(key string) Spec {
	return Spec{Repository: "github.com/o/r", Key: key, Policy: value.Hash([]byte("policy")), Input: value.Map{"private": "never print this", "number": json.Number("9007199254740993")}}
}
func submit(t *testing.T, s *Store, in Spec) Job {
	t.Helper()
	j, err := s.Submit(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
func claim(t *testing.T, s *Store, id string) Claim {
	t.Helper()
	c, err := s.Claim(t.Context())
	if err != nil || id != c.ID {
		t.Fatal(id, c.Job, err)
	}
	return c
}
func idle(t *testing.T, s *Store) {
	t.Helper()
	if c, err := s.Claim(t.Context()); !errors.Is(err, ErrIdle) {
		t.Fatal(c.Job, err)
	}
}
func TestAdmissionAndRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: filepath.Join(t.TempDir(), "path ? and #")}
	s := open(t, loc)
	in := spec("same")
	in.PR = 1
	original := submit(t, s, in)
	if j := submit(t, s, in); j != original {
		t.Fatal(j)
	}
	in.Input["private"] = "changed"
	if _, err := s.Submit(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	c := claim(t, s, original.ID)
	if c.Spec.Input["private"] != "never print this" || c.Spec.Input["number"] != json.Number("9007199254740993") {
		t.Fatal("payload changed")
	}
	b, err := json.Marshal(c)
	if err != nil || strings.Contains(string(b), c.token) || strings.Contains(string(b), "private") {
		t.Fatal("claim leaked")
	}
	id := tasks.ID()
	if err := s.Bind(ctx, c, id); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(ctx, c, id); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.Bind(ctx, c, tasks.ID()), ErrOwner) {
		t.Fatal("workflow rebound")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r := open(t, loc)
	idle(t, r)
	j, err := r.Get(ctx, c.ID)
	if err != nil || j.Workflow != id || j.State != "running" {
		t.Fatal(j, err)
	}
	if err := r.Finish(ctx, c, "succeeded"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(r.Finish(ctx, c, "failed"), ErrOwner) {
		t.Fatal("stale completion")
	}
	if j := submit(t, r, c.Spec); j.ID != original.ID || j.State != "succeeded" {
		t.Fatal(j)
	}
	if other, err := Open(ctx, loc, 10); err == nil {
		other.Close()
		t.Fatal("global capacity changed")
	}
}

func TestIndependentConnections(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	stores := make([]*Store, 8)
	for i := range stores {
		stores[i] = open(t, loc)
	}
	var wg sync.WaitGroup
	ids := make(chan string, len(stores))
	for _, s := range stores {
		wg.Go(func() {
			j, err := s.Submit(ctx, spec("same"))
			if err != nil {
				t.Error(err)
				return
			}
			ids <- j.ID
		})
	}
	wg.Wait()
	close(ids)
	first := <-ids
	for id := range ids {
		if id != first {
			t.Fatal("duplicate")
		}
	}
	for i := range 7 {
		submit(t, stores[0], spec(fmt.Sprint(i)))
	}
	claimed := make(chan Claim, len(stores))
	for _, s := range stores {
		wg.Go(func() {
			c, err := s.Claim(ctx)
			if errors.Is(err, ErrIdle) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			claimed <- c
		})
	}
	wg.Wait()
	close(claimed)
	if len(claimed) != 4 {
		t.Fatal("unexpected capacity", len(claimed))
	}
	idle(t, stores[0])
	seen := map[string]bool{}
	for c := range claimed {
		if seen[c.ID] {
			t.Fatal("duplicate claim")
		}
		seen[c.ID] = true
		if err := stores[1].Finish(ctx, c, "succeeded"); err != nil {
			t.Fatal(err)
		}
	}
	page, err := stores[0].List(ctx, 0, 4)
	if err != nil || len(page) != 4 {
		t.Fatal(page, err)
	}
	for _, j := range page {
		if !seen[j.ID] || j.State != "succeeded" {
			t.Fatal("out of order", j)
		}
	}
	rest, err := stores[0].List(ctx, page[3].Sequence, 4)
	if err != nil || len(rest) != 4 || rest[0].State != "queued" {
		t.Fatal(rest, err)
	}
}

func TestResourceOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := open(t, storage.Locations{Home: t.TempDir()})
	a := spec("both")
	a.PR, a.Branch, a.BranchRepository = 2, "fix/topic", "github.com/fork/r"
	owner := claim(t, s, submit(t, s, a).ID)
	b := spec("same PR")
	b.PR = 2
	byPR := submit(t, s, b)
	d := spec("same branch")
	d.Repository, d.Branch = "github.com/fork/r", "fix/topic"
	byBranch := submit(t, s, d)
	independent := spec("independent")
	independent.Branch = "fix/topic"
	claim(t, s, submit(t, s, independent).ID)
	idle(t, s)
	if err := s.Finish(ctx, owner, "succeeded"); err != nil {
		t.Fatal(err)
	}
	second := claim(t, s, byPR.ID)
	claim(t, s, byBranch.ID)
	if err := s.Finish(ctx, second, "interrupted"); err != nil {
		t.Fatal(err)
	}
	b.Key = "wait for reconciliation"
	submit(t, s, b)
	idle(t, s)
}

func TestOrderingAndDependencies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := open(t, storage.Locations{Home: t.TempDir()})
	now := time.Unix(172800, 0)
	s.now = func() time.Time { return now }
	old := submit(t, s, spec("old"))
	urgent := spec("urgent")
	urgent.Priority = 9
	a := claim(t, s, submit(t, s, urgent).ID)
	dependent := spec("dependent")
	dependent.Priority = 9
	dependent.Depends = []string{a.ID}
	waiting := submit(t, s, dependent)
	now = now.Add(9 * time.Minute)
	urgent.Key = "another"
	newer := submit(t, s, urgent)
	claim(t, s, old.ID)
	claim(t, s, newer.ID)
	idle(t, s)
	if err := s.Finish(ctx, a, "succeeded"); err != nil {
		t.Fatal(err)
	}
	c := claim(t, s, waiting.ID)
	if err := s.Finish(ctx, c, "failed"); err != nil {
		t.Fatal(err)
	}
	dependent.Key = "failed predecessor"
	dependent.Depends = []string{c.ID}
	submit(t, s, dependent)
	idle(t, s)
	missing := spec("missing")
	missing.Depends = []string{tasks.ID()}
	if _, err := s.Submit(ctx, missing); err == nil {
		t.Fatal("unknown dependency")
	}
	missing.Depends = nil
	claim(t, s, submit(t, s, missing).ID)
}

func TestSchedulerStorage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	s := open(t, loc)
	for _, name := range []string{"refs/heads/fix", "../fix", "a//b", "foo.lock", "name\x00suffix", "x y"} {
		in := spec("bad")
		in.Branch = name
		if _, err := s.Submit(ctx, in); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := s.db.ExecContext(ctx, "PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(ctx, loc, 4); err == nil {
		other.Close()
		t.Fatal("newer schema")
	}
	root, _ := loc.Path("tasks")
	path := filepath.Join(root, "service", "queue.sqlite")
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".original", path); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(ctx, loc, 4); err == nil {
		other.Close()
		t.Fatal("symlink")
	}
}

func TestConcurrentClaimsShareBranch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	a, b := open(t, loc), open(t, loc)
	for i := range 2 {
		in := spec(fmt.Sprint(i))
		in.PR = i + 1
		in.Branch = "topic"
		submit(t, a, in)
	}
	errs := make(chan error, 2)
	for _, store := range []*Store{a, b} {
		go func() { _, err := store.Claim(ctx); errs <- err }()
	}
	one, two := <-errs, <-errs
	if !(one == nil && errors.Is(two, ErrIdle) || two == nil && errors.Is(one, ErrIdle)) {
		t.Fatal(one, two)
	}
}

func TestPrivateQueuePreservesEvidence(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	root, err := loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(root, "plugin-runs", tasks.ID(), "run.json")
	if err := storage.Atomic(original, []byte("prior workflow")); err != nil {
		t.Fatal(err)
	}
	s := open(t, loc)
	c := claim(t, s, submit(t, s, spec("private")).ID)
	if err := s.Finish(t.Context(), c, "blocked"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(original)
	if err != nil || string(data) != "prior workflow" {
		t.Fatal("existing evidence changed", err)
	}
	if info, err := os.Stat(filepath.Join(root, "service", "queue.sqlite")); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal(info, err)
	}
}

func TestRecoverReservations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := open(t, storage.Locations{Home: t.TempDir()})
	a := spec("original")
	a.PR = 4
	active := claim(t, s, submit(t, s, a).ID)
	id, err := s.Reserve(ctx, active)
	if err != nil || id != active.ID {
		t.Fatal(id, err)
	}
	if err := s.Bind(ctx, active, id); err != nil {
		t.Fatal(err)
	}
	a.Key, a.Priority = "later", 9
	later := submit(t, s, a)
	if err := s.Mode(ctx, "paused"); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	if !errors.Is(s.Finish(ctx, active, "succeeded"), ErrOwner) {
		t.Fatal("prior process retained claim")
	}
	if err := s.Mode(ctx, "active"); err != nil {
		t.Fatal(err)
	}
	restored := claim(t, s, id)
	if !restored.Recovering || !restored.Admitted || restored.Workflow != id {
		t.Fatal("admission not retained")
	}
	idle(t, s)
	if err := s.Finish(ctx, restored, "interrupted"); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	restored = claim(t, s, id)
	if err := s.Finish(ctx, restored, "succeeded"); err != nil {
		t.Fatal(err)
	}
	claim(t, s, later.ID)
}

func TestInstallationPin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	s := open(t, loc)
	repo, dir := "github.com/o/r", t.TempDir()
	if err := s.Register(ctx, repo, dir); err != nil {
		t.Fatal(err)
	}
	pin := value.Hash([]byte("identity"))
	if err := s.PinInstallation(ctx, repo, dir, pin); err != nil {
		t.Fatal(err)
	}
	other := open(t, loc)
	if err := other.PinInstallation(ctx, repo, dir, value.Hash([]byte("different"))); err == nil {
		t.Fatal("pin changed")
	}
	if err := other.PinInstallation(ctx, repo, t.TempDir(), pin); err == nil {
		t.Fatal("directory changed")
	}
	if got, err := other.Installation(ctx, repo); err != nil || got != pin {
		t.Fatal(got, err)
	}
}

func TestIssueBranchReservation(t *testing.T) {
	t.Parallel()
	s := open(t, storage.Locations{Home: t.TempDir()})
	ctx := t.Context()
	issue := spec("issue")
	issue.Trigger = &Trigger{Kind: "issue", Number: 7, Source: value.MustDigest("source")}
	j := submit(t, s, issue)
	c, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	follow := spec("maintenance")
	follow.PR = 9
	follow.Branch = "dk-workflows/" + j.ID
	next := submit(t, s, follow)
	if _, err = s.Claim(ctx); !errors.Is(err, ErrIdle) {
		t.Fatal("PR raced the original issue", err)
	}
	if err = s.Finish(ctx, c, "blocked"); err != nil {
		t.Fatal(err)
	}
	if claim, err := s.Claim(ctx); err != nil || claim.ID != next.ID {
		t.Fatal(claim, err)
	}
}
