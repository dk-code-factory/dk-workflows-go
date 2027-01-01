package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func taskDefinitionFixture(t *testing.T) (context.Context, *Store, value.Map, string) {
	t.Helper()
	s, spec, _ := testStore(t)
	ctx := WithTaskPolicy(t.Context(), config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, t.TempDir())
	path := value.String(value.Obj(value.Obj(spec["skill"])["resources"])["resource"])
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, path)
	if err != nil {
		t.Fatal(err)
	}
	d := value.Map{"skill_identity": "example:inspect", "resources": value.Map{"input": relative}, "responsibility": "inspect", "assigned_instructions": "Read the input", "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true}
	return ctx, s, value.Map{"definition": d}, path
}
func TestSavedTaskResume(t *testing.T) {
	t.Parallel()
	ctx, s, item, path := taskDefinitionFixture(t)
	request := value.Map{"tasks": []any{item}, "run": "run", "cycle": "one"}
	prepared, err := s.PrepareTasks(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(prepared["tasks"])[0])
	id := value.String(value.Obj(row["claim"])["id"])
	key := value.String(row["key"])
	if row["action"] != "invoke" || !value.Text(id) {
		t.Fatal(row)
	}
	s = &Store{s.Root, s.Subject}
	saved, err := s.SavedTaskSpec(ctx, key)
	if err != nil || !value.Equal(saved, row["assignment"]) || value.Obj(value.Obj(saved["skill"])["resources"])["input"] != path {
		t.Fatal(saved, err)
	}
	request["tasks"] = []any{value.Map{"key": key}}
	reopened, err := s.PrepareTasks(ctx, request)
	if err != nil || value.Obj(value.List(reopened["tasks"])[0])["action"] != "recover_required" {
		t.Fatal(reopened, err)
	}
	c, err := CaptureSpec(ctx, saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Finish(ctx, c, id, []byte("primary"), checklistReport(true), "complete"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	inspect := func() value.Map {
		t.Helper()
		status, err := s.ResumeTasks(ctx, []any{key}, "run", true)
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(value.List(status["tasks"])[0])
	}
	if got := inspect(); got["reusable"] != true {
		t.Fatal(got)
	}
	if err = os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := inspect(); got["reason"] != "changed_inputs" {
		t.Fatal(got)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := inspect(); got["reason"] != "refresh_required" || value.Obj(got["diagnostic"])["code"] != "evidence_missing" {
		t.Fatal(got)
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("resume changed state", err)
	}
}

func TestTaskDefinitionsPreserveRoleAndNativeRequirements(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	d := value.Obj(item["definition"])
	d["skill_identity"] = "dk-workflows:dk-pr-review"
	d["responsibility"] = "finding-verification"
	request := value.Map{"tasks": []any{item}}
	if _, err := s.PrepareTasks(ctx, request); err == nil {
		t.Fatal("missing native contract")
	}
	d["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": "test-1", "passes": []any{}}
	result, err := s.PrepareTasks(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(result["tasks"])[0])
	assignment := value.Obj(row["assignment"])
	if value.Obj(assignment["behavior_configuration"])["role"] != "finding-verification" || value.Obj(value.Obj(row["native"])["binding"])["claim"] != value.Obj(row["claim"])["id"] {
		t.Fatal(row)
	}
}

func TestTaskExplanationHashesInstructions(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	old := value.Merge(c.Components, value.Map{"options": value.Map{"x/y~z": "private prior instructions"}})
	c.Components = value.Merge(c.Components, value.Map{"options": value.Map{"x/y~z": "private replacement instructions"}})
	c.Fingerprint = value.MustDigest(c.Components)
	row := s.InspectTask(c, value.Map{"components": old}, true)
	changes := value.List(value.Obj(row["explanation"])["changes"])
	if len(changes) != 1 || !value.Equal(changes[0], value.Map{"path": "/options/x~1y~0z", "change": "changed", "old": value.Map{"sha256": value.MustDigest("private prior instructions")}, "new": value.Map{"sha256": value.MustDigest("private replacement instructions")}}) {
		t.Fatal(changes)
	}
}

// The managed entry, run ledger and exact original envelope come from
// dk-workflows 5.17.1 tests/fixtures/task-state-v2.json.
func TestManagedV2Fixture(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, content := range map[string]string{"skill.md": "Fixture worker instructions\n", "user.txt": "Original fixture assignment\n", "context.txt": "Original governing evidence\n"} {
		if err := storage.Atomic(filepath.Join(dir, name), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	fixture, err := storage.Read("testdata/managed-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	original := value.Obj(fixture["manifest"])
	const key = "50492cbf36a26f5de2125ed1cdcc4961f99ef2fdf06327df3e320c419e118225"
	entry := value.Obj(value.Obj(original["entries"])[key])
	loc := storage.Locations{Home: t.TempDir()}
	s, err := New(loc, "github.com/acme/project", "https://github.com/acme/project/pull/7", dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if err = storage.Atomic(path, []byte(value.String(fixture["original"]))); err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(s.Manifest(), original); err != nil {
		t.Fatal(err)
	}
	ctx := WithTaskPolicy(t.Context(), config.Loader{Locations: loc}, dir)
	for range 2 {
		got, err := s.PrepareTasks(ctx, value.Map{"tasks": []any{value.Map{"key": key}}})
		if err != nil || value.Obj(value.List(got["tasks"])[0])["action"] != "reuse" {
			t.Fatal(got, err)
		}
	}
	if err = absoluteTaskPaths(value.Obj(value.Obj(entry["managed"])["definition"]), dir); err != nil {
		t.Fatal(err)
	}
	after, err := s.Read()
	if err != nil || !value.Equal(after, original) {
		t.Fatal("changed original completion or run ledger", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != fixture["original"] {
		t.Fatal("changed upstream result", err)
	}
}

func TestManagedChecklistOnlyRefresh(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	request := value.Map{"tasks": []any{item}, "run": "run", "cycle": "cycle"}
	prepare := func() value.Map {
		t.Helper()
		result, err := s.PrepareTasks(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(value.List(result["tasks"])[0])
	}
	primary := prepare()
	c, err := CaptureSpec(ctx, value.Obj(primary["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(primary["claim"])["id"])
	if _, err = s.Finish(ctx, c, id, []byte("result"), checklistReport(true), "complete"); err != nil {
		t.Fatal(err)
	}
	before := checkEntry(t, s, c)
	value.Obj(item["definition"])["checklist"] = value.Map{"items": []any{value.Map{"id": "extra", "text": "check another requirement"}}}
	next := prepare()
	if next["action"] != "recheck" || next["claim"] != id || len(value.List(value.Obj(next["checklist"])["items"])) != 5 {
		t.Fatal(next)
	}
	after := checkEntry(t, s, c)
	if !value.Equal(before["attempts"], after["attempts"]) || !value.Equal(before["result"], after["result"]) {
		t.Fatal("repeated analysis")
	}
	if _, err = s.SubmitChecklist(ctx, c, id, value.String(next["round"]), []byte("old"), checklistReport(true)); err == nil {
		t.Fatal("accepted stale checklist")
	}
	if again := prepare(); again["round"] != next["round"] {
		t.Fatal(again)
	}
}

func TestConcurrentManagedPrepare(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	request := value.Map{"tasks": []any{item}}
	results := make(chan string, 4)
	for range cap(results) {
		go func() {
			result, err := s.PrepareTasks(ctx, request)
			if err != nil {
				results <- err.Error()
				return
			}
			results <- value.String(value.Obj(value.List(result["tasks"])[0])["action"])
		}()
	}
	counts := map[string]int{}
	for range cap(results) {
		counts[<-results]++
	}
	if counts["invoke"] != 1 || counts["recover_required"] != 3 {
		t.Fatal(counts)
	}
}

func TestBehaviorAssetCapture(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	d := value.Obj(item["definition"])
	d["skill_identity"] = "dk-workflows:dk-ci"
	resources := value.Obj(d["resources"])
	resources["behavior_entry"] = resources["input"]
	raw, err := s.taskDefinition(ctx, item, false)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := CaptureSpec(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	files := value.Obj(value.Obj(capture.Components["skill"])["resources"])
	assets := value.Obj(raw["behavior_assets"])
	if len(assets) != 3 || !value.Equal(files["behavior_entry"], files["input"]) || value.Obj(files["behavior_entry_"])["sha256"] != assets["behavior_entry"] || value.Obj(files["behavior_default"])["sha256"] != assets["behavior_default"] {
		t.Fatal(files, assets)
	}
	for key := range assets {
		next := value.Clone(raw).(value.Map)
		value.Obj(next["behavior_assets"])[key] = "changed"
		if _, err := CaptureSpec(ctx, next); err == nil {
			t.Fatal("changed asset accepted", key)
		}
	}
	reopened, err := s.taskDefinition(ctx, value.Clone(item).(value.Map), true)
	if err != nil || !value.Equal(raw, reopened) {
		t.Fatal(err, reopened)
	}
	// Legacy tasks did not bind bundled assets and must preserve identity.
	delete(d, "behavior_assets_version")
	old, err := s.taskDefinition(ctx, item, true)
	if err != nil || old["behavior_assets"] != nil {
		t.Fatal(err, old)
	}
	previous, err := CaptureSpec(ctx, old)
	if err != nil || previous.Key != capture.Key || previous.Fingerprint == capture.Fingerprint {
		t.Fatal(err, previous.Key)
	}
	d["behavior"] = value.Map{"behavior": value.Map{"default": value.Map{"override": "Use local policy"}}}
	replacement, err := s.taskDefinition(ctx, item, false)
	if err != nil {
		t.Fatal(err)
	}
	selected := value.Obj(replacement["behavior_assets"])
	if len(selected) != 2 || selected["behavior_default"] != nil || selected["behavior_entry"] != assets["behavior_entry"] || selected["behavior_contract"] != assets["behavior_contract"] {
		t.Fatal(selected)
	}
	if _, err := CaptureSpec(ctx, replacement); err != nil {
		t.Fatal(err)
	}
}

func TestResumeAcrossRuns(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	prepare := func(run string, item value.Map) value.Map {
		t.Helper()
		result, err := s.PrepareTasks(ctx, value.Map{"run": run, "cycle": "one", "tasks": []any{item}})
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(value.List(result["tasks"])[0])
	}
	first := prepare("first", item)
	c, err := CaptureSpec(ctx, value.Obj(first["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(first["claim"])["id"])
	if _, err := s.Finish(ctx, c, id, []byte("done"), checklistReport(true), "complete"); err != nil {
		t.Fatal(err)
	}
	second := prepare("second", value.Merge(item, value.Map{"definition": value.Map{"responsibility": "inspect-other"}}))
	status, err := s.Status("second")
	if err != nil || len(value.List(status["tasks"])) != 1 || value.Obj(value.List(status["tasks"])[0])["key"] != second["key"] {
		t.Fatal(status, err)
	}
	resumed, err := s.ResumeTasks(ctx, []any{first["key"]}, "second", false)
	if err != nil || len(value.List(resumed["tasks"])) != 1 || value.Obj(value.List(resumed["tasks"])[0])["reusable"] != true || len(value.List(resumed["unfinished"])) != 1 {
		t.Fatal(resumed, err)
	}
}

func TestUnmanagedResumeDiagnostic(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	if _, err := s.Start(t.Context(), c, StartOptions{}); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.ResumeTasks(t.Context(), nil, "", false)
	if err != nil || len(value.List(resumed["unmanaged"])) != 1 {
		t.Fatal(resumed, err)
	}
	row := value.Obj(value.List(resumed["unmanaged"])[0])
	diagnostic := value.Obj(row["diagnostic"])
	if diagnostic["code"] != "definition_required" || !value.Equal(value.Obj(diagnostic["action"])["artifacts"], []any{s.Manifest() + "#/entries/" + c.Key}) {
		t.Fatal(row)
	}
}
