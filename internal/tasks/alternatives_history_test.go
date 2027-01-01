package tasks

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAlternativeRoutes(t *testing.T) {
	t.Parallel()
	binding := value.Map{"sha256": "request"}
	entry := func(owner, kind, stage string, request value.Map) value.Map {
		return value.Map{"managed": value.Map{"kind": kind, "stage": stage, "skill": owner}, "claim": value.Map{"id": "active"}, "components": value.Map{"inputs": value.Map{"architecture_request": request}}}
	}
	entries := value.Map{"a": entry("review", "architecture", "assessment", binding), "b": entry("fix", "assessed-alternatives", "assessment", nil)}
	check := func(owner string, request value.Map, include bool, want string) {
		t.Helper()
		got := alternativeRoute(entries, owner, request, include)
		if value.String(got["owner"]) != want || want == "review" && got["kind"] != "alternatives" {
			t.Fatal(got)
		}
	}
	check("fix", nil, true, "review")
	check("fix", nil, false, "")
	entries["c"] = entry("review", "alternatives", "selection", binding)
	check("fix", nil, false, "review")
	entries["d"] = entry("fix", "assessed-alternatives", "inventory", nil)
	check("review", nil, true, "fix")
	check("fix", binding, true, "review")
	check("review", value.Map{"sha256": "other"}, true, "")
	entries["e"] = entry("manual", "assessed-alternatives", "comparison", nil)
	check("manual", nil, true, "manual")
}

func TestAlternativeHistoryAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, spec, _ := testStore(t)
	value.Obj(spec["task"])["id"] = "architecture-selection-review"
	spec["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": "1", "passes": []any{}}
	spec["checklist"] = value.Map{"required": true}
	spec["options"] = value.Map{"architecture": value.Map{"stage": "selection"}}
	c, err := CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.Start(ctx, c, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	items := []any{}
	for _, raw := range value.List(c.TaskContract["items"]) {
		items = append(items, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"original"}})
	}
	report["checklist"] = items
	report["choice"] = "keep"
	claim := value.Obj(start["claim"])
	observed, err := NativeBinding(c.Components, claim)
	if err != nil {
		t.Fatal(err)
	}
	observed["availability"], observed["inventory_complete"], observed["passes"] = "available", true, []any{}
	observed["invocation"] = value.Map{"handle": "original-worker", "state": "completed", "output_sha256": value.Hash([]byte("original")), "receipt": "terminal"}
	proof, err := value.Canonical(observed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishNative(ctx, c, value.String(claim["id"]), []byte("original"), report, "complete", proof); err != nil {
		t.Fatal(err)
	}
	mutate := func(fn func(value.Map)) {
		t.Helper()
		if err := s.transaction(ctx, func(m value.Map) error { fn(value.Obj(value.Obj(m["entries"])[c.Key])); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	mutate(func(e value.Map) {
		e["managed"] = value.Map{"kind": "architecture", "stage": "selection", "definition": value.Map{"git": value.Map{"head": "untrusted"}, "checklist": value.Map{"max_checks": 8}}}
	})
	if err = os.Remove(value.String(value.Obj(value.Obj(spec["skill"])["resources"])["resource"])); err != nil {
		t.Fatal(err)
	}
	s = &Store{s.Root, s.Subject}
	prior, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.AlternativeHistory(c.Key, "")
	if err != nil || value.Obj(got["report"])["choice"] != "keep" || got["current_alignment_required"] != true || got["native_handle"] != "original-worker" || value.Obj(got["commits"])["head"] != nil {
		t.Fatal(got, err)
	}
	expected, err := Resource(value.String(got["reference"]))
	if err != nil {
		t.Fatal(err)
	}
	original := checkEntry(t, s, c)
	if path, err := s.impactSelection(original, expected); err != nil || path != got["reference"] {
		t.Fatal(path, err)
	}
	if _, err := s.impactSelection(original, value.Map{"sha256": "changed"}); err == nil {
		t.Fatal("accepted different selection")
	}
	snapshot, err := s.LegacyAlternativeStages(fixOwner)
	if err != nil || snapshot["owner"] != reviewOwner || !value.Equal(value.Obj(value.Obj(snapshot["stages"])["selection"])["record"], got) {
		t.Fatal(snapshot, err)
	}
	route, err := s.AlternativeHistory("", "")
	if err != nil || value.Obj(route["route"])["kind"] != "alternatives" {
		t.Fatal(route, err)
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(prior) != string(after) {
		t.Fatal("history mutated state", err)
	}
	reject := func() {
		t.Helper()
		if _, err := s.AlternativeHistory(c.Key, ""); err == nil {
			t.Fatal("accepted damaged history")
		}
	}
	mutate(func(e value.Map) { value.Obj(e["managed"])["stage"] = "alignment" })
	reject()
	mutate(func(e value.Map) { value.Obj(e["managed"])["stage"] = "selection"; e["invalidated"] = "stale" })
	reject()
	mutate(func(e value.Map) { delete(e, "invalidated"); value.Obj(e["checklist"])["outcome"] = "best_effort" })
	reject()
	mutate(func(e value.Map) { value.Obj(e["checklist"])["outcome"] = "complete" })
	if err = os.Remove(value.String(got["reference"])); err != nil {
		t.Fatal(err)
	}
	reject()
}

func TestInitialReviewMetadata(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pr.json")
	if err := storage.Write(path, value.Map{"body": "original"}); err != nil {
		t.Fatal(err)
	}
	capture, err := ResourceContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	key := "architecture_current_pr"
	entry := value.Map{"managed": value.Map{"kind": "architecture", "stage": "assessment", "definition": value.Map{"inputs": value.Map{key: path}}}, "components": value.Map{"inputs": value.Map{key: capture}}}
	if _, err := initialAlternativeEntry(value.Map{"a": entry, "b": entry}, reviewOwner, "comparison"); err == nil {
		t.Fatal("duplicate initial records")
	}
	inputs := value.Map{"alternatives_current_pr": "other"}
	if err := pinReviewMetadata(entry, inputs); err != nil || inputs["alternatives_current_pr"] != path {
		t.Fatal(inputs, err)
	}
	if err := storage.Write(path, value.Map{"body": "changed"}); err != nil {
		t.Fatal(err)
	}
	changed, err := ResourceContext(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkReviewMetadata(entry, Capture{Components: value.Map{"inputs": value.Map{"alternatives_current_pr": changed}}}); err == nil {
		t.Fatal("accepted changed metadata")
	}
}

func TestHistoricalManualRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, other := filepath.Join(root, "original"), filepath.Join(root, "copy")
	artifact := value.Map{"id": "old", "instruction": "reconsider", "source": "message"}
	for _, file := range []string{path, other} {
		if err := storage.Write(file, artifact); err != nil {
			t.Fatal(err)
		}
	}
	capture, err := ResourceContext(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	m := value.Map{"kind": "assessed-alternatives", "skill": reviewOwner, "stage": "inventory", "definition": value.Map{"inputs": value.Map{"architecture_request": path}}}
	entries := value.Map{"original": value.Map{"managed": m, "components": value.Map{"inputs": value.Map{"architecture_request": capture}}}}
	if _, err := requestArtifact(ctx, path, reviewOwner, nil); err == nil {
		t.Fatal("unbound request")
	}
	if _, err := requestArtifact(ctx, other, reviewOwner, entries); err == nil {
		t.Fatal("copied request")
	}
	if _, err := requestArtifact(ctx, path, fixOwner, entries); err == nil {
		t.Fatal("changed owner")
	}
	if got, err := requestArtifact(ctx, path, reviewOwner, entries); err != nil || got["id"] != "old" || !value.Equal(got["resource"], capture) || !capturedRequest(value.Obj(value.Obj(entries["original"])["components"]), got) {
		t.Fatal(got, err)
	}
	m["kind"] = "architecture"
	if _, err := requestArtifact(ctx, path, reviewOwner, entries); err == nil {
		t.Fatal("changed chain")
	}
	m["kind"] = "assessed-alternatives"
	if err := storage.Write(path, value.Merge(artifact, value.Map{"id": "new", "origin": "user", "skill": "dk-workflows:dk-pr-review-alternatives"})); err != nil {
		t.Fatal(err)
	}
	if _, err := requestArtifact(ctx, path, reviewOwner, entries); err == nil {
		t.Fatal("overwritten source")
	}
	if _, err := requestArtifact(ctx, path, reviewOwner, nil); err != nil {
		t.Fatal(err)
	}
}
