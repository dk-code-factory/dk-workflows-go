package tasks

import (
	"context"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func testStore(t *testing.T) (*Store, value.Map, Capture) {
	t.Helper()
	root := t.TempDir()
	loc := storage.Locations{Home: root, Env: func(s string) string { return filepath.Join(root, s) }}
	s, e := New(loc, "github.com/owner/repo", "https://github.com/owner/repo/pull/7", "")
	if e != nil {
		t.Fatal(e)
	}
	resource := filepath.Join(root, "resource.txt")
	if e = os.WriteFile(resource, []byte("frozen upstream resource\n"), 0600); e != nil {
		t.Fatal(e)
	}
	spec := value.Map{"repository": s.Subject["repository"], "pr": s.Subject["pr"], "task": value.Map{"id": "draft-changes", "instructions": "Inspect this frozen input"}, "skill": value.Map{"identity": "example:review", "resources": value.Map{"resource": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true, "cacheable": true}
	c, e := CaptureSpec(context.Background(), spec)
	if e != nil {
		t.Fatal(e)
	}
	return s, spec, c
}
func TestFrozenPythonCaptureAndUnestablishedReviewEvidence(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	value.Obj(spec["task"])["id"] = "review-changes"
	c, e := CaptureSpec(context.Background(), spec)
	if e != nil {
		t.Fatal(e)
	}
	frozen, e := storage.Read("testdata/capture.json")
	if e != nil {
		t.Fatal(e)
	}
	if c.Key != frozen["key"] || c.Fingerprint != frozen["fingerprint"] || !value.Equal(c.Components, frozen["components"]) {
		t.Fatal("Go capture differs from Python contract")
	}
	manifest, e := storage.Read("testdata/manifest.json")
	if e != nil {
		t.Fatal(e)
	}
	envelope, e := storage.Read("testdata/result.json")
	if e != nil {
		t.Fatal(e)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[c.Key])
	path := filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if e = storage.Write(path, envelope); e != nil {
		t.Fatal(e)
	}
	if e = storage.Write(s.Manifest(), manifest); e != nil {
		t.Fatal(e)
	}
	r := s.Describe(c, entry)
	if r["reusable"] != false || r["reason"] != "missing_contract" {
		t.Fatalf("review completion without execution evidence accepted: %v", r)
	}
	after, e := s.Read()
	if e != nil {
		t.Fatal(e)
	}
	if !value.Equal(manifest, after) {
		t.Fatal("rewrote existing work or unknown fields")
	}
}
func TestAtomicClaimCompletionAndFreshProcessReuse(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	var invoked atomic.Int32
	var claim string
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := s.Start(context.Background(), c, StartOptions{})
			if e != nil {
				t.Error(e)
				return
			}
			if r["action"] == "invoke" {
				invoked.Add(1)
				mu.Lock()
				claim = value.String(value.Obj(r["claim"])["id"])
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if invoked.Load() != 1 {
		t.Fatal("duplicate claims", invoked.Load())
	}
	if _, e := s.Finish(context.Background(), c, claim, []byte("original"), value.Map{"complete": true, "findings": []any{}}, "complete"); e != nil {
		t.Fatal(e)
	}
	reopened := &Store{s.Root, s.Subject}
	r, e := reopened.Start(context.Background(), c, StartOptions{})
	if e != nil || r["action"] != "reuse" {
		t.Fatal(r, e)
	}
}
func TestChangedInputsKeepClaimAndBudget(t *testing.T) {
	t.Parallel()
	s, spec, c := testStore(t)
	r, e := s.Start(context.Background(), c, StartOptions{Run: "run", Cycle: "1"})
	if e != nil {
		t.Fatal(e)
	}
	claim := value.String(value.Obj(r["claim"])["id"])
	value.Obj(spec["task"])["instructions"] = "changed input"
	changed, e := CaptureSpec(context.Background(), spec)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Finish(context.Background(), changed, claim, []byte("report"), value.Map{"complete": true}, "complete"); e == nil {
		t.Fatal("accepted stale result")
	}
	m, e := s.Read()
	if e != nil {
		t.Fatal(e)
	}
	if value.Obj(value.Obj(value.Obj(m["entries"])[c.Key])["claim"])["id"] != claim {
		t.Fatal("lost original claim")
	}
	budget, e := ReviewBudget(value.Obj(value.Obj(m["runs"])["run"]))
	if e != nil || value.Int(budget["used"]) != 1 {
		t.Fatal(budget, e)
	}
}
func TestDamagedManifestNeverReset(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	if e := storage.Write(s.Manifest(), value.Map{"contract": 99, "sentinel": "retain"}); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(s.Manifest())
	if _, e := s.Start(context.Background(), c, StartOptions{}); e == nil {
		t.Fatal("accepted unknown contract")
	}
	after, _ := os.ReadFile(s.Manifest())
	if string(before) != string(after) {
		t.Fatal("reset retained state")
	}
}
