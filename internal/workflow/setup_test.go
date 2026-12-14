package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func setupWrite(t *testing.T, root, path, text string) {
	t.Helper()
	if err := storage.Atomic(filepath.Join(root, path), []byte(text)); err != nil {
		t.Fatal(err)
	}
}
func TestSetupNativeDeliveryAndAcceptanceFreshness(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "unrelated", "selected"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			directory := t.TempDir()
			loader := config.Loader{Locations: loc}
			repo := "github.com/o/r"
			setupWrite(t, directory, "src/AGENTS.md", "Selected rule: preserve callback order")
			setupWrite(t, directory, "other/AGENTS.md", "Unrelated rule")
			setupWrite(t, directory, "src/input.go", "package fixture")
			paths := []string{"src/input.go"}
			request := Request{ID: "setup-native", Role: "verifier", Invocation: config.Invocation{Skill: "test:assessment", Options: value.Map{}}, Inputs: value.Map{"repository_setup": value.Map{"forged": "instructions"}}, Binding: &StageBinding{Paths: &paths}}
			calls := 0
			sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude, Model: "fixture"}
			sdk.Backend = leafBackend(func(_ context.Context, n agents.Request) (agents.Response, error) {
				calls++
				payload, err := value.Object([]byte(n.Prompt[strings.IndexByte(n.Prompt, '{'):]))
				if err != nil {
					return agents.Response{}, err
				}
				selected := value.Obj(payload["repository_setup"])
				sources := value.List(selected["sources"])
				if len(sources) != 1 || value.Obj(sources[0])["path"] != "src/AGENTS.md" || !strings.Contains(value.String(value.Obj(sources[0])["text"]), "preserve callback order") {
					return agents.Response{}, fmt.Errorf("selected live guidance did not reach SDK: %v", selected)
				}
				if !strings.Contains(n.Agent.Instructions, "Source selection does not grant permissions") {
					return agents.Response{}, fmt.Errorf("source authority boundary missing")
				}
				switch change {
				case "selected":
					if err := storage.Atomic(filepath.Join(directory, "src/AGENTS.md"), []byte("New selected rule")); err != nil {
						return agents.Response{}, err
					}
				case "unrelated":
					if err := storage.Atomic(filepath.Join(directory, "other/AGENTS.md"), []byte("New unrelated rule")); err != nil {
						return agents.Response{}, err
					}
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["fixture"],"summary":"read supplied guidance"}`}, nil
			})
			out, err := sdk.Execute(ctx, request)
			if change == "selected" {
				if err == nil || out.Complete || out.Evidence == "" || len(out.Original) == 0 {
					t.Fatal("changed selected guidance accepted or native evidence lost", out, err)
				}
			} else if err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			if calls != 1 {
				t.Fatal("unexpected native execution count", calls)
			}
		})
	}
}
func TestSetupFailedRefreshAndAffectedCapabilitiesBlockBeforeNative(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	loader := config.Loader{Locations: loc}
	repo := "github.com/o/r"
	p, _ := loader.ScopePath(repo)
	raw := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "private rules", "error": "refresh failed"}}}}
	a := config.Admission{ID: "refresh-failed", Scope: repo, Domain: "settings", Expected: value.MustDigest(value.Map{}), Patch: raw, Request: "Record the failed refresh", Source: "user:refresh", Quote: "failed refresh"}
	if _, err := loader.Admit(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	calls := 0
	sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude, Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls++
		return agents.Response{}, fmt.Errorf("blocked work reached provider")
	})}
	if _, err := sdk.Execute(context.Background(), Request{ID: "blocked", Role: "verifier", Invocation: config.Invocation{Skill: "test:assessment", Options: value.Map{}}}); err == nil || calls != 0 {
		t.Fatal("failed refresh launched native work", err, calls)
	}
	after, _ := storage.Read(p)
	if !value.Equal(after, raw) {
		t.Fatal("failed refresh was cleared", after)
	}
}
func TestSetupManagedRestartPreservesSiblingsAndOriginals(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	setupWrite(t, f.directory, "src/AGENTS.md", "Preserve callbacks")
	setupWrite(t, f.directory, "other/AGENTS.md", "Preserve sibling")
	setupWrite(t, f.directory, "src/input.go", "source")
	setupWrite(t, f.directory, "other/input.go", "other")
	runtime := Runtime{Engine: &Engine{Config: f.definition.Config}, Locations: f.loc, Repository: "github.com/o/r", Directory: f.directory}
	f.definition.Refresh = runtime.RefreshSetupContext
	f.before = runtime.RefreshSetupContext
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"src/input.go"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"other/input.go"}, "inputs": []any{}}}}
		return r
	}
	f.configure = func(_ *Engine, m *ManagedWorker) {
		sdk := &SDKWorker{Config: f.definition.Config, Directory: f.directory, Repository: "github.com/o/r", Provider: agents.Claude, Model: "fixture"}
		sdk.OnResult = sdk.RecordResult
		sdk.Backend = leafBackend(func(_ context.Context, n agents.Request) (agents.Response, error) {
			payload, err := value.Object([]byte(n.Prompt[strings.IndexByte(n.Prompt, '{'):]))
			if err != nil {
				return agents.Response{}, err
			}
			id := value.String(payload["assignment"])
			f.counts[id]++
			return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":[],"summary":"fixture"}`)}, nil
		})
		m.Worker = sdk
	}
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	originals := map[string]value.Map{}
	for k, v := range value.Obj(before["entries"]) {
		saved, err := f.store.Saved(value.Obj(v))
		if err != nil {
			t.Fatal(err)
		}
		originals[k] = saved
	}
	if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal("unchanged restart failed", out, err)
	}
	setupWrite(t, f.directory, "src/AGENTS.md", "Changed callback rule")
	out, err := f.resume(t, tasks.Continuation{})
	rows := lifecycleTasks(t, out)
	if err == nil || len(rows) != 2 || !strings.Contains(rows[0].Error, "needs-refresh") || !rows[1].Reused {
		t.Fatal("guidance change did not preserve unrelated sibling", out, err)
	}
	after, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("setup refresh reset or consumed budgets")
	}
	for key, original := range originals {
		current, err := f.store.Saved(value.Obj(value.Obj(after["entries"])[key]))
		if err != nil || !value.Equal(current, original) {
			t.Fatal("original lost", key, err)
		}
	}
	if f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
		t.Fatal("native work replayed", f.counts)
	}
	if _, err := os.Stat(filepath.Join(f.directory, "src/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
}

func TestSetupValidationRechecksGuidanceAndRequiredCapabilities(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"guidance", "capability"} {
		t.Run(change, func(t *testing.T) {
			b, request, calls := validationFixture(t, "ci")
			setupWrite(t, b.Directory, "AGENTS.md", "Use exact targeted tests")
			tools, err := b.Tools(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			tool := validationTool(t, tools, "run_validation")
			if change == "guidance" {
				setupWrite(t, b.Directory, "AGENTS.md", "Changed validation guidance")
			} else {
				p, _ := b.Config.ScopePath(b.Repository)
				if err := storage.Write(p, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "future-adapter", "kind": "capability", "required": true}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := runValidation(tool, "targeted_test"); err == nil || *calls != 0 {
				t.Fatal("stale/missing setup reached executor", err, *calls)
			}
		})
	}
}
