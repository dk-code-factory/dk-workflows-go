package tasks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskGuidanceBinding(t *testing.T) {
	t.Parallel()
	_, spec, base := testStore(t)
	dir := t.TempDir()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	ctx := WithTaskPolicy(t.Context(), loader, dir)
	bound, err := BindTaskGuidance(ctx, spec)
	if err != nil || !value.Equal(bound, spec) {
		t.Fatal(bound, err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := storage.Atomic(filepath.Join(dir, name), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	write("AGENTS.md", "original")
	write("CONTRIBUTING.md", "required")
	if _, err = CaptureSpec(ctx, spec); err == nil {
		t.Fatal("missed newly discovered instructions")
	}
	bound, err = BindTaskGuidance(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	c, err := CaptureSpec(ctx, bound)
	if err != nil || c.Key != base.Key || c.Fingerprint == base.Fingerprint {
		t.Fatal(c, err)
	}
	if _, err = CaptureSpec(t.Context(), bound); err == nil {
		t.Fatal("accepted stale policy without live checkout")
	}
	write("AGENTS.md", "changed")
	if _, err = CaptureSpec(ctx, bound); err == nil || value.Obj(diagnostics.Failure(err)["diagnostic"])["code"] != "stale_inputs" {
		t.Fatal("reused stale instructions")
	}
	root, err := loader.Locations.Path("config")
	if err != nil {
		t.Fatal(err)
	}
	repository := value.String(spec["repository"])
	path := filepath.Join(root, "repositories", value.Hash([]byte(repository))[:24]+"-instructions.json")
	if err = storage.Write(path, value.Map{"version": 1, "repository": repository, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{}}}); err != nil {
		t.Fatal(err)
	}
	human, err := BindTaskGuidance(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	write("AGENTS.md", "unselected")
	if _, err = CaptureSpec(ctx, human); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err = os.Symlink(filepath.Join(dir, "AGENTS.md"), link); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{link, dir, filepath.Join(dir, "AGENTS.md")} {
		value.Obj(human["inputs"])["excluded"] = resource
		if _, err = CaptureSpec(ctx, human); err == nil {
			t.Fatal("included excluded guidance", resource)
		}
	}
}

func TestTaskBehaviorBinding(t *testing.T) {
	t.Parallel()
	_, spec, _ := testStore(t)
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	ctx := WithTaskPolicy(t.Context(), loader, t.TempDir())
	skill := "dk-workflows:dk-pr-review"
	repo := value.String(spec["repository"])
	role, err := loader.Behavior(skill, "default", repo, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec["behavior_configuration"] = value.Map{"skill": skill, "role": "default"}
	value.Obj(spec["options"])["behavior"] = value.MustDigest(role.Prompt)
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal(err)
	}
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	write := func(role string) {
		t.Helper()
		if err := storage.Write(path, value.Map{"skill_defaults": value.Map{skill: value.Map{"behavior": value.Map{role: value.Map{"append": "extra"}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	write("finding-verification")
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal("unrelated role invalidated task", err)
	}
	write("default")
	if _, err = CaptureSpec(ctx, spec); err == nil {
		t.Fatal("accepted changed role")
	}
}

func TestTaskSkillSelection(t *testing.T) {
	t.Parallel()
	_, spec, _ := testStore(t)
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	ctx := WithTaskPolicy(t.Context(), loader, t.TempDir())
	repo := value.String(spec["repository"])
	owner := "dk-workflows:dk-pr-review"
	configured, err := loader.Effective(owner, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := selectedOccurrence(configured.Options["tasks"], 0)
	if err != nil {
		t.Fatal(err)
	}
	call, err := loader.TaskCall(raw, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	skill := value.String(call["skill"])
	actual, err := loader.Effective(skill, repo, "", value.Obj(call["options"]))
	if err != nil {
		t.Fatal(err)
	}
	spec["options"] = value.Map{"configured": actual.Options, "invocation": call, "process_limits": configured.Options["limits"], "process_permissions": configured.Options["permissions"]}
	spec["skill_options_configuration"] = value.Map{"skill": skill, "repository": repo, "upstream": nil, "options": call["options"], "call": raw}
	selection := value.Map{"skill": owner, "repository": repo, "upstream": nil, "kind": "tasks", "options": value.Map{}, "index": 0, "owner_limits": configured.Options["limits"], "owner_permissions": configured.Options["permissions"]}
	spec["skill_configuration"] = selection
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"process_limits", "process_permissions"} {
		options := value.Obj(spec["options"])
		old := options[field]
		delete(options, field)
		if _, err = CaptureSpec(ctx, spec); err == nil {
			t.Fatal("allowed execution to drop", field)
		}
		options[field] = old
	}
	for _, change := range []value.Map{{"index": -1}, {"index": 1}, {"owner_permissions": value.Map{}}, {"owner_limits": value.Map{}}, {"repository": "github.com/other/r"}} {
		changed := value.Clone(selection).(value.Map)
		for k, v := range change {
			changed[k] = v
		}
		spec["skill_configuration"] = changed
		if _, err = CaptureSpec(ctx, spec); err == nil {
			t.Fatal("accepted changed selection", change)
		}
	}
	spec["skill_configuration"] = selection
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"skill_defaults": value.Map{skill: value.Map{"instructions": "changed instructions"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = CaptureSpec(ctx, spec); err == nil {
		t.Fatal("accepted changed skill defaults")
	}
}

func TestTaskProcessSelection(t *testing.T) {
	t.Parallel()
	_, spec, _ := testStore(t)
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	ctx := WithTaskPolicy(t.Context(), loader, t.TempDir())
	repo := value.String(spec["repository"])
	selection := value.Map{"sources": []any{}, "upstream": nil, "process": "pr-fix", "kind": "task", "task": "read_feedback", "index": nil, "phase": nil}
	spec["configuration"] = selection
	process, _, err := loader.TaskProcess(selection, repo)
	if err != nil {
		t.Fatal(err)
	}
	options := value.Map{"process_permissions": process["permissions"], "process_limits": process["limits"], "invocation": value.Obj(process["tasks"])["read_feedback"]}
	spec["options"] = options
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"process_permissions", "process_limits", "invocation"} {
		old := options[field]
		options[field] = value.Map{}
		if _, err = CaptureSpec(ctx, spec); err == nil {
			t.Fatal("accepted changed process", field)
		}
		options[field] = old
	}
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	hook := value.Map{"skill": "example:inspect"}
	write := func(hooks []any) {
		t.Helper()
		if err := storage.Write(path, value.Map{"processes": value.Map{"pr-fix": value.Map{"hooks": value.Map{"before_cycle": hooks}}}}); err != nil {
			t.Fatal(err)
		}
	}
	write([]any{hook})
	selection["index"], selection["phase"], selection["kind"], selection["task"] = 0, "before_cycle", "hook", nil
	occurrence := value.Map{"run": "run", "cycle": "cycle", "process": "pr-fix", "phase": "before_cycle"}
	options["hook_phase"] = value.Map{"occurrence": occurrence, "hooks": []any{hook}}
	options["cycle_hook"] = value.Merge(occurrence, value.Map{"index": 0})
	options["invocation"] = hook
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal(err)
	}
	write([]any{hook, hook})
	if _, err = CaptureSpec(ctx, spec); err == nil {
		t.Fatal("accepted later hook edit")
	}
	delete(selection, "upstream")
	selection["sources"] = []any{path}
	write([]any{hook})
	if _, err = CaptureSpec(ctx, spec); err != nil {
		t.Fatal(err)
	}
	selection["sources"] = []any{"relative"}
	if _, err = CaptureSpec(ctx, spec); err == nil {
		t.Fatal("accepted relative configuration source")
	}
}

func TestTaskLegacyPermissionDefault(t *testing.T) {
	t.Parallel()
	old := value.Map{"permissions": value.Map{"push_commits": true}}
	current := value.Merge(old, value.Map{"permissions": value.Map{"dismiss_suggestions": false}})
	if !sameTaskOptions(current, old) {
		t.Fatal("did not recognize disabled default")
	}
	value.Obj(current["permissions"])["dismiss_suggestions"] = true
	if sameTaskOptions(current, old) {
		t.Fatal("accepted additional permission")
	}
}

func TestBoundRoleSelection(t *testing.T) {
	t.Parallel()
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	local := value.Map{"default": value.Map{"override": "selected"}, "failure-diagnosis": value.Map{"append": "sibling"}}
	selection := value.Map{"role": "default", "behavior": local}
	definition := value.Map{"skill_identity": "dk-workflows:dk-ci", "behavior": selection}
	bind := func() (value.Map, error) {
		spec := value.Map{"repository": "github.com/o/r", "task": value.Map{"id": "check", "instructions": "original"}, "options": value.Map{}}
		return spec, bindTaskBehavior(l, spec, definition)
	}
	spec, err := bind()
	if err != nil || len(value.Obj(value.Obj(spec["behavior_configuration"])["behavior"])) != 1 || len(local) != 2 {
		t.Fatal(spec, err)
	}
	local["failure-diagnosis"] = value.Map{"append": "different sibling"}
	if next, err := bind(); err != nil || !value.Equal(next, spec) {
		t.Fatal(next, err)
	}
	local["failure-diagnosis"] = value.Map{"append": " "}
	if _, err := bind(); err == nil {
		t.Fatal("invalid sibling silently dropped")
	}
	delete(local, "failure-diagnosis")
	selection["extra"] = true
	if _, err := bind(); err == nil {
		t.Fatal("unsupported selection key accepted")
	}
}

func TestCapturePolicyInputs(t *testing.T) {
	t.Parallel()
	_, spec, _ := testStore(t)
	ctx := WithTaskPolicy(t.Context(), config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, t.TempDir())
	git := value.Map{"checkout": t.TempDir(), "target": "main", "head": "HEAD", "base": "main"}
	for _, patch := range []value.Map{
		{"git": false}, {"git": nil}, {"git": value.Merge(git, value.Map{"checkout": ""})},
		{"git": value.Merge(git, value.Map{"history": 1})}, {"git": value.Merge(git, value.Map{"head_sensitive": "false"})},
		{"options": value.Map{"invocation": false}}, {"options": nil},
		{"governing_inputs_complete": "true", "cacheable": false}, {"cacheable": 1},
		{"native_review": false}, {"native_review": value.Map{"schema": 2, "required": true}},
	} {
		draft := value.Merge(spec, patch)
		value.Obj(draft["skill"])["resources"] = value.Map{"missing": filepath.Join(t.TempDir(), "absent")}
		if _, err := CaptureSpec(ctx, draft); err == nil || os.IsNotExist(err) {
			t.Fatalf("failed to reject before capture %v: %v", patch, err)
		}
	}
}
