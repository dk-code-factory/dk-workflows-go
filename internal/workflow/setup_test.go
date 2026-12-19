package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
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
			t.Parallel()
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
func TestSetupFailedRefreshBlocksBeforeNative(t *testing.T) {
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
	for _, scope := range []string{"root", "subdirectory"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			if scope == "subdirectory" {
				setupWrite(t, f.directory, "src/input.go", "wrong same-named checkout-root source")
				f.directory = filepath.Join(f.directory, "pkg")
				f.definition.Directory = f.directory
			}
			f.finishBlocked = true
			setupWrite(t, f.directory, "src/AGENTS.md", "Preserve callbacks SETUP_GUIDANCE_TEXT_NOT_RETAINED")
			setupWrite(t, f.directory, "other/AGENTS.md", "Preserve sibling")
			setupWrite(t, f.directory, "src/input.go", "source")
			setupWrite(t, f.directory, "other/input.go", "other")
			if err := os.Symlink("src", filepath.Join(f.directory, "selected_alias")); err != nil {
				t.Fatal(err)
			}
			if _, err := tasks.Git(context.Background(), f.directory, "add", "selected_alias"); err != nil {
				t.Fatal(err)
			}
			runtime := Runtime{Engine: &Engine{Config: f.definition.Config}, Locations: f.loc, Repository: "github.com/o/r", Directory: f.directory}
			f.definition.Refresh = runtime.RefreshSetupContext
			f.before = runtime.RefreshSetupContext
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"selected_alias/input.go"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"other/input.go"}, "inputs": []any{}}}}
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
			if err := filepath.WalkDir(filepath.Join(f.store.Root, "inputs"), func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				b, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if strings.Contains(string(b), "SETUP_GUIDANCE_TEXT_NOT_RETAINED") {
					return fmt.Errorf("guidance text persisted in managed snapshot %s", path)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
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
		})
	}
}

func TestSetupValidationRechecksGuidanceAndRequiredCapabilities(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"guidance", "capability"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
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

func TestSetupUnavailableCapabilityBlocksOnlyAffectedSDKSkills(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	loader := config.Loader{Locations: loc}
	repo := "github.com/o/r"
	p, _ := loader.ScopePath(repo)
	if err := storage.Write(p, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "unimplemented-service", "kind": "capability", "required": true, "skills": []any{"example:affected"}}}}}}); err != nil {
		t.Fatal(err)
	}
	for _, skill := range []string{"example:affected", "example:unrelated"} {
		t.Run(skill, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			calls := 0
			sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude, Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
				calls++
				if skill == "example:affected" {
					return agents.Response{}, fmt.Errorf("blocked capability reached provider")
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["offline"],"summary":"unrelated task"}`}, nil
			})}
			out, err := sdk.Execute(ctx, Request{ID: skill, Role: "verifier", Invocation: config.Invocation{Skill: skill, Options: value.Map{}}})
			if skill == "example:affected" {
				if err == nil || calls != 0 || out.Accepted || out.Evidence != "" || len(out.Original) != 0 {
					t.Fatal("capability blocker invented/started native work", out, err, calls)
				}
			} else if err != nil || !out.Complete || calls != 1 {
				t.Fatal("unaffected skill blocked", out, err, calls)
			}
		})
	}
}

func TestSetupValidationDiscoveryWorkIsPerBatch(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "ci")
	for n := 0; n < 128; n++ {
		setupWrite(t, b.Directory, fmt.Sprintf("dependencies/pkg%d/package.json", n), `{"description":"`+strings.Repeat("unused manifest ", 256)+`"}`)
	}
	prototype := b.Operations[0]
	many := []ValidationOperation{}
	for n := 0; n < 32; n++ {
		op := prototype
		op.ID = fmt.Sprintf("recipe-%d", n)
		many = append(many, op)
	}
	measure := func(ops []ValidationOperation, refresh bool) (config.SetupWork, error) {
		t.Helper()
		b.Operations = ops
		var work config.SetupWork
		ctx := config.WithSetupWorkObserver(context.Background(), func(w config.SetupWork) {
			work.Discoveries += w.Discoveries
			work.Entries += w.Entries
			work.ManifestReads += w.ManifestReads
		})
		if !refresh {
			_, err := b.Tools(ctx, request)
			return work, err
		}
		b.GoTests = true
		r := Runtime{Directory: b.Directory, Validation: b}
		tools, _, err := r.validationTools(ctx, request)
		if err != nil {
			return work, err
		}
		if work.Discoveries != 1 || work.ManifestReads != 0 {
			t.Fatalf("initial refresh admission multiplied setup discovery: %+v", work)
		}
		work = config.SetupWork{}
		_, err = validationTool(t, tools, "refresh_validation").Execute(ctx, []byte(`{}`))
		return work, err
	}
	single, err := measure(many[:1], false)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := measure(many, false)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := measure(many, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, work := range []config.SetupWork{single, batch, refreshed} {
		if work.Discoveries != 1 || work.ManifestReads != 0 || work.Entries != single.Entries {
			t.Fatalf("recipe count multiplied discovery or read unused manifest bytes: single=%+v batch=%+v refresh=%+v", single, batch, refreshed)
		}
	}
}

func TestSetupPhysicalAliasGuidanceDeliveryAndAcceptance(t *testing.T) {
	t.Parallel()
	for _, binding := range []string{"file-alias", "directory-alias", "directory-alias-file"} {
		for _, change := range []string{"changed", "unreadable"} {
			t.Run(binding+"/"+change, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				directory := t.TempDir()
				loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
				setupWrite(t, directory, "actual/sub/input.go", "source")
				setupWrite(t, directory, "actual/sub/AGENTS.md", "Physical destination guidance")
				setupWrite(t, directory, "other/input.go", "sibling")
				setupWrite(t, directory, "other/AGENTS.md", "Sibling guidance")
				scope := "alias"
				if binding == "file-alias" {
					scope = "alias.go"
					if err := os.Symlink("actual/sub/input.go", filepath.Join(directory, scope)); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Symlink("actual", filepath.Join(directory, "alias")); err != nil {
						t.Fatal(err)
					}
					if binding == "directory-alias-file" {
						scope = "alias/sub/input.go"
					}
				}
				calls := 0
				sdk := &SDKWorker{Config: loader, Directory: directory, Repository: "github.com/o/r", Provider: agents.Claude, Backend: leafBackend(func(_ context.Context, n agents.Request) (agents.Response, error) {
					calls++
					payload, err := value.Object([]byte(n.Prompt[strings.IndexByte(n.Prompt, '{'):]))
					if err != nil {
						return agents.Response{}, err
					}
					rows := value.List(value.Obj(payload["repository_setup"])["sources"])
					expected := "actual/sub/AGENTS.md"
					if payload["assignment"] == "sibling" {
						expected = "other/AGENTS.md"
					}
					if len(rows) != 1 || value.Obj(rows[0])["path"] != expected || value.String(value.Obj(rows[0])["text"]) == "" {
						return agents.Response{}, fmt.Errorf("logical alias did not consume physical guidance: %v", payload)
					}
					if payload["assignment"] != "sibling" {
						text := "Changed physical guidance"
						if change == "unreadable" {
							text = "\x00invalid guidance"
						}
						if err := storage.Atomic(filepath.Join(directory, "actual/sub/AGENTS.md"), []byte(text)); err != nil {
							return agents.Response{}, err
						}
					}
					return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["offline"],"summary":"physical guidance fixture"}`}, nil
				})}
				paths := []string{scope}
				request := Request{ID: "affected", Role: "verifier", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}}
				out, err := sdk.Execute(ctx, request)
				if err == nil || out.Complete || out.Evidence == "" || len(out.Original) == 0 || calls != 1 {
					t.Fatal("changed/unreadable physical guidance accepted or evidence lost", out, err, calls)
				}
				if change == "unreadable" {
					again, err := sdk.Execute(ctx, request)
					if err == nil || again.Accepted || calls != 1 {
						t.Fatal("unreadable physical guidance reached provider", again, err, calls)
					}
				}
				other := []string{"other/input.go"}
				request.ID = "sibling"
				request.Binding = &StageBinding{Paths: &other}
				sibling, err := sdk.Execute(ctx, request)
				if err != nil || !sibling.Complete || calls != 2 {
					t.Fatal("unrelated sibling consumed physical blocker", sibling, err, calls)
				}
			})
		}
	}
}

func TestSetupAliasSelectionPreservesConfiguredExclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	directory := t.TempDir()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	repo := "github.com/o/r"
	setupWrite(t, directory, "actual/sub/input.go", "source")
	setupWrite(t, directory, "actual/sub/AGENTS.md", "\x00excluded invalid source")
	if err := os.Symlink("actual", filepath.Join(directory, "alias")); err != nil {
		t.Fatal(err)
	}
	a := config.Admission{ID: "exclude", Scope: repo, Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "all", "include": []any{}, "exclude": []any{"actual/sub/AGENTS.md"}}}, Request: "Exclude this repository source", Source: "user:original", Quote: "Exclude this repository source"}
	if _, err := loader.Admit(ctx, a); err != nil {
		t.Fatal(err)
	}
	paths := []string{"alias/sub/input.go"}
	sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude}
	_, prompt, err := sdk.Prepare(ctx, Request{ID: "excluded", Role: "verifier", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}})
	if err != nil || strings.Contains(prompt, "excluded invalid source") {
		t.Fatal("excluded source became physical-alias guidance", prompt, err)
	}
}

func TestSetupDefaultSDKLoaderPreservesReadOnlyPreparationAndExplicitErrors(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	directory := t.TempDir()
	sdk := &SDKWorker{Directory: directory, Provider: agents.Claude}
	request := Request{ID: "default", Role: "verifier", Invocation: config.Invocation{Instructions: "Verify", Options: value.Map{}}}
	if _, _, err := sdk.Prepare(context.Background(), request); err != nil {
		t.Fatal("zero-loader preparation rejected defaults", err)
	}
	if _, err := os.Stat(filepath.Join(root, "dk-workflows", "v2")); !os.IsNotExist(err) {
		t.Fatal("default preparation wrote private state", err)
	}
	if err := storage.Write(filepath.Join(root, "dk-workflows", "v2", "user.json"), value.Map{"schema_version": 2}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sdk.Prepare(context.Background(), request); err == nil {
		t.Fatal("default loader hid newer actual private settings")
	}
	sdk.Config = config.Loader{Locations: storage.Locations{Home: t.TempDir(), Env: func(key string) string {
		if key == "XDG_CONFIG_HOME" {
			return "relative-invalid"
		}
		return ""
	}}}
	if _, _, err := sdk.Prepare(context.Background(), request); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatal("explicit malformed locations replaced by defaults", err)
	}
}

func TestSetupValidationChangeDuringExecutionRetainsResultAndRevokesCompletion(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "ci")
	op := b.Operations[0]
	b.Operations = []ValidationOperation{op}
	setupWrite(t, b.Directory, "AGENTS.md", "Original validation guidance")
	execute := b.Operations[0].Execute
	b.Operations[0].Execute = func(ctx context.Context) (value.Map, error) {
		result, err := execute(ctx)
		if err != nil {
			return result, err
		}
		if err = storage.Atomic(filepath.Join(b.Directory, "AGENTS.md"), []byte("Changed during executor")); err != nil {
			return result, err
		}
		return result, nil
	}
	tools, err := b.Tools(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
	if err == nil || *calls != 1 || value.Obj(result)["selected_test_and_necessary_compilation"] != true {
		t.Fatal("post-execution setup change accepted or original executor result lost", result, err, *calls)
	}
}

func TestSetupInvestigatorBoundaryRequiresTrustedSDKContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	directory := t.TempDir()
	repo := "github.com/o/r"
	setupWrite(t, directory, "AGENTS.md", "CUSTOM_REPOSITORY_GUIDANCE_FOR_NORMAL_WORK")
	admission := config.Admission{ID: "trusted-boundary", Scope: repo, Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "custom", "include": []any{"AGENTS.md"}, "exclude": []any{}}}, Request: "Select this repository guidance", Source: "user:original", Quote: "Select this repository guidance"}
	if _, err := loader.Admit(ctx, admission); err != nil {
		t.Fatal(err)
	}
	request := Request{ID: "boundary", Role: "repository-decision-verify", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{"bounded_context": true}}}
	sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude}
	_, prompt, err := sdk.Prepare(ctx, request)
	if err != nil || !strings.Contains(prompt, "CUSTOM_REPOSITORY_GUIDANCE_FOR_NORMAL_WORK") {
		t.Fatal("role/options bypassed normal selected guidance", prompt, err)
	}
	sdk.BoundedContext = true
	sdk.Directory = t.TempDir()
	_, prompt, err = sdk.Prepare(ctx, request)
	if err != nil || strings.Contains(prompt, "CUSTOM_REPOSITORY_GUIDANCE_FOR_NORMAL_WORK") {
		t.Fatal("trusted isolated worker adopted/misresolved repository guidance", prompt, err)
	}
	path, _ := loader.ScopePath(repo)
	if err := storage.Write(path, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "unavailable-broker-service", "kind": "capability", "required": true}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = sdk.Prepare(ctx, request); err == nil {
		t.Fatal("trusted isolation bypassed required capability gate")
	}
}

func TestSetupGitSubdirectorySDKCoordinatesAndAcceptance(t *testing.T) {
	t.Parallel()
	for _, binding := range []string{"file.go", "alias.go"} {
		for _, change := range []string{"changed", "unreadable"} {
			t.Run(binding+"/"+change, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				root := t.TempDir()
				if _, err := tasks.Git(ctx, root, "init"); err != nil {
					t.Fatal(err)
				}
				setupWrite(t, root, "file.go", "wrong root source")
				setupWrite(t, root, "pkg/file.go", "task source")
				setupWrite(t, root, "pkg/AGENTS.md", "Task directory guidance")
				setupWrite(t, root, "pkg/actual/input.go", "task source")
				setupWrite(t, root, "pkg/actual/AGENTS.md", "Physical alias guidance")
				setupWrite(t, root, "other/file.go", "sibling")
				setupWrite(t, root, "other/AGENTS.md", "Sibling guidance")
				if err := os.Symlink("actual/input.go", filepath.Join(root, "pkg/alias.go")); err != nil {
					t.Fatal(err)
				}
				calls := 0
				sdk := &SDKWorker{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Directory: filepath.Join(root, "pkg"), Repository: "github.com/o/r", Provider: agents.Claude}
				sdk.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(sdk.Directory, false, r) }
				sdk.Backend = leafBackend(func(ctx context.Context, n agents.Request) (agents.Response, error) {
					calls++
					payload, err := value.Object([]byte(n.Prompt[strings.IndexByte(n.Prompt, '{'):]))
					if err != nil {
						return agents.Response{}, err
					}
					raw, _ := value.Canonical(value.Obj(payload["repository_setup"])["sources"])
					text := string(raw)
					expected := "Task directory guidance"
					if payload["assignment"] == "sibling" {
						expected = "Sibling guidance"
					}
					if !strings.Contains(text, expected) {
						return agents.Response{}, fmt.Errorf("task-relative guidance missing: %s", text)
					}
					if payload["assignment"] != "sibling" {
						if binding == "alias.go" && !strings.Contains(text, "Physical alias guidance") {
							return agents.Response{}, fmt.Errorf("physical guidance missing: %s", text)
						}
						read := false
						for _, tool := range n.Agent.Tools {
							if tool.Name != "read_file" {
								continue
							}
							args, _ := value.Canonical(value.Map{"path": binding})
							result, err := tool.Execute(ctx, args)
							if err != nil {
								return agents.Response{}, err
							}
							encoded, _ := value.Canonical(result)
							if !strings.Contains(string(encoded), "task source") || strings.Contains(string(encoded), "wrong root source") {
								return agents.Response{}, fmt.Errorf("wrong task source: %s", encoded)
							}
							if _, err := tool.Execute(ctx, []byte(`{"path":"../file.go"}`)); err == nil {
								return agents.Response{}, errors.New("setup enlarged repository tool scope")
							}
							read = true
						}
						if !read {
							return agents.Response{}, errors.New("missing repository read tool")
						}
						changed := "Changed task directory guidance"
						if change == "unreadable" {
							changed = "\x00invalid task guidance"
						}
						if err := storage.Atomic(filepath.Join(root, "pkg/AGENTS.md"), []byte(changed)); err != nil {
							return agents.Response{}, err
						}
					}
					return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["fixture"],"summary":"subdirectory"}`}, nil
				})
				paths := []string{binding}
				request := Request{ID: "affected", Role: "verifier", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}}
				out, err := sdk.Execute(ctx, request)
				if err == nil || out.Complete || out.Evidence == "" || len(out.Original) == 0 || calls != 1 {
					t.Fatal("subdirectory change accepted or original result lost", out, err, calls)
				}
				if change == "unreadable" {
					again, err := sdk.Execute(ctx, request)
					if err == nil || again.Accepted || calls != 1 {
						t.Fatal("unreadable task guidance reached native", again, err, calls)
					}
				}
				sdk.Directory = filepath.Join(root, "other")
				sibling := []string{"file.go"}
				request.ID = "sibling"
				request.Binding = &StageBinding{Paths: &sibling}
				out, err = sdk.Execute(ctx, request)
				if err != nil || !out.Complete || calls != 2 {
					t.Fatal("unaffected sibling blocked", out, err, calls)
				}
			})
		}
	}
}

func TestSetupGitSubdirectoryManagedAndValidationConsumers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, request, calls := validationFixture(t, "ci")
	root := b.Directory
	if _, err := tasks.Git(ctx, root, "init"); err != nil {
		t.Fatal(err)
	}
	setupWrite(t, root, "pkg/regression_test.go", "task test")
	setupWrite(t, root, "pkg/AGENTS.md", "Task validation guidance")
	setupWrite(t, root, "other/AGENTS.md", "\x00unrelated unreadable guidance")
	b.Directory = filepath.Join(root, "pkg")
	b.Operations = b.Operations[:1]
	paths := []string{"regression_test.go"}
	request.Binding = &StageBinding{Paths: &paths}
	runtime := Runtime{Engine: &Engine{Config: b.Config}, Directory: b.Directory, Repository: b.Repository}
	managed, err := runtime.RefreshSetupContext(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	sources := value.List(value.Obj(managed.Inputs["repository_setup"])["sources"])
	if len(sources) != 1 || value.Obj(sources[0])["path"] != "pkg/AGENTS.md" || value.Text(value.Obj(sources[0])["text"]) {
		t.Fatal("wrong managed task references", managed.Inputs)
	}
	tools, err := b.Tools(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	setupWrite(t, root, "pkg/AGENTS.md", "\x00unreadable task validation guidance")
	if _, err := runtime.RefreshSetupContext(ctx, request); err == nil {
		t.Fatal("managed task lost unreadable guidance blocker")
	}
	if _, err := runValidation(validationTool(t, tools, "run_validation"), b.Operations[0].ID); err == nil || *calls != 0 {
		t.Fatal("validation missed task guidance blocker", err, *calls)
	}
}

func TestSetupFailedValidationStillObservesPostCallback(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "changed", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			b, request, calls := validationFixture(t, "ci")
			b.Operations = b.Operations[:1]
			setupWrite(t, b.Directory, "AGENTS.md", "Original guidance")
			original := errors.New("original executor failure")
			result := value.Map{"original_result": "retained"}
			b.Operations[0].Execute = func(context.Context) (value.Map, error) {
				*calls++
				if change != "unchanged" {
					text := "Changed guidance"
					if change == "unreadable" {
						text = "\x00invalid guidance"
					}
					if err := storage.Atomic(filepath.Join(b.Directory, "AGENTS.md"), []byte(text)); err != nil {
						return result, errors.Join(original, err)
					}
				}
				return result, original
			}
			var discoveries int
			ctx := config.WithSetupWorkObserver(context.Background(), func(w config.SetupWork) { discoveries += w.Discoveries })
			tools, err := b.Tools(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			discoveries = 0
			args, _ := value.Canonical(value.Map{"operation": b.Operations[0].ID})
			got, err := validationTool(t, tools, "run_validation").Execute(ctx, args)
			if !errors.Is(err, original) || !value.Equal(got, result) || *calls != 1 || discoveries != 2 {
				t.Fatal("failed callback skipped observation or lost original result/error", got, err, *calls, discoveries)
			}
			if change != "unchanged" && (!strings.Contains(err.Error(), "setup") || err == original) {
				t.Fatal("freshness failure omitted", err)
			}
			if change == "unchanged" && err != original {
				t.Fatal("unchanged setup changed original error", err)
			}
		})
	}
}

func TestSetupDocumentationAssetsDoNotBlockSelectedSDKGuidance(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"all", "human"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			directory := t.TempDir()
			loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
			repo := "github.com/o/r"
			setupWrite(t, directory, "src/file.go", "unrelated selected source")
			texts := map[string]string{"CONTRIBUTING": "Exact extensionless contributor rule", "docs/development/README": "Conventional contributor directory readme", "DEVELOPMENT.en.rst": "Contributor prose variant rule", "docs/development/build.adoc": "Documentation contributor rule"}
			for path, text := range texts {
				setupWrite(t, directory, path, text)
			}
			setupWrite(t, directory, ".cursorrules", "Exact extensionless automation rule")
			setupWrite(t, directory, ".cursor/rules/build.mdc", "Cursor automation rule")
			for _, path := range []string{"docs/development/architecture.png", "docs/development/diagram.svg", "contributing-logo.png", "developmentHelper.go", ".cursor/rules/logo.png"} {
				setupWrite(t, directory, path, "\x89PNG\x00ordinary asset")
			}
			setupWrite(t, directory, "docs/development/example.py", "print('ordinary example code')")
			if mode == "human" {
				a := config.Admission{ID: "human-mode", Scope: repo, Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": mode, "include": []any{}, "exclude": []any{}}}, Request: "Select contributor guidance", Source: "user:original", Quote: "Select contributor guidance"}
				if _, err := loader.Admit(ctx, a); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude, Backend: leafBackend(func(_ context.Context, n agents.Request) (agents.Response, error) {
				calls++
				payload, err := value.Object([]byte(n.Prompt[strings.IndexByte(n.Prompt, '{'):]))
				if err != nil {
					return agents.Response{}, err
				}
				rows := value.List(value.Obj(payload["repository_setup"])["sources"])
				expected := len(texts)
				if mode == "all" {
					expected += 2
				}
				if len(rows) != expected {
					return agents.Response{}, fmt.Errorf("wrong guidance selection: %v", rows)
				}
				seen := map[string]string{}
				for _, row := range rows {
					source := value.Obj(row)
					seen[value.String(source["path"])] = value.String(source["text"])
				}
				for path, text := range texts {
					if seen[path] != text {
						return agents.Response{}, fmt.Errorf("selected text not delivered: %s %v", path, seen)
					}
				}
				if (seen[".cursor/rules/build.mdc"] != "") != (mode == "all") || (seen[".cursorrules"] != "") != (mode == "all") {
					return agents.Response{}, fmt.Errorf("automation source choice changed: %v", seen)
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["fixture"],"summary":"selected contributor guidance"}`}, nil
			})}
			paths := []string{"src/file.go"}
			out, err := sdk.Execute(ctx, Request{ID: "unrelated-source", Role: "verifier", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}})
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal("ordinary documentation assets blocked native work", out, err, calls)
			}
		})
	}
}

func TestSetupRecognizedAndExplicitBadGuidanceStillBlocksSDK(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, path, mode, damage string
		explicit                 bool
	}{
		{"all-recognized-invalid-utf8", "CONTRIBUTING.md", "all", "utf8", false},
		{"human-recognized-nul", "docs/development/build.rst", "human", "nul", false},
		{"human-recognized-symlink", "CONTRIBUTING", "human", "symlink", false},
		{"all-recognized-oversized", "DEVELOPMENT.txt", "all", "oversized", false},
		{"all-cursor-invalid", ".cursor/rules/build.mdc", "all", "nul", false},
		{"all-explicit-asset", "docs/development/architecture.png", "all", "utf8", true},
		{"human-explicit-asset", "docs/development/architecture.png", "human", "nul", true},
		{"custom-explicit-missing", "custom-rule.bin", "custom", "missing", true},
		{"custom-explicit-symlink", "custom-rule.bin", "custom", "symlink", true},
		{"custom-explicit-oversized", "custom-rule.bin", "custom", "oversized", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			directory := t.TempDir()
			loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
			repo := "github.com/o/r"
			setupWrite(t, directory, "src/file.go", "unrelated source")
			setupWrite(t, directory, "docs/development/guide.md", "Valid contributor rule")
			switch test.damage {
			case "utf8":
				setupWrite(t, directory, test.path, "\xffinvalid guidance")
			case "nul":
				setupWrite(t, directory, test.path, "\x00invalid guidance")
			case "oversized":
				setupWrite(t, directory, test.path, strings.Repeat("x", 1024*1024+1))
			case "symlink":
				setupWrite(t, directory, "regular.txt", "Valid text target")
				if err := os.MkdirAll(filepath.Dir(filepath.Join(directory, test.path)), 0700); err != nil {
					t.Fatal(err)
				}
				target, err := filepath.Rel(filepath.Dir(filepath.Join(directory, test.path)), filepath.Join(directory, "regular.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(directory, test.path)); err != nil {
					t.Fatal(err)
				}
			}
			include := []any{}
			if test.explicit {
				include = append(include, test.path)
			}
			a := config.Admission{ID: "selected-source", Scope: repo, Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": test.mode, "include": include, "exclude": []any{}}}, Request: "Retain selected repository instructions", Source: "user:original", Quote: "Retain selected repository instructions"}
			if _, err := loader.Admit(ctx, a); err != nil {
				t.Fatal(err)
			}
			calls := 0
			sdk := &SDKWorker{Config: loader, Directory: directory, Repository: repo, Provider: agents.Claude, Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
				calls++
				return agents.Response{}, errors.New("blocked source reached native")
			})}
			paths := []string{"src/file.go"}
			out, err := sdk.Execute(ctx, Request{ID: "blocked", Role: "verifier", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}})
			if err == nil || !strings.Contains(err.Error(), test.path) || calls != 0 || out.Accepted || out.Complete || out.Evidence != "" || len(out.Original) != 0 || len(out.NativeReceipt) != 0 {
				t.Fatal("bad recognized/explicit guidance was waived or invented native result", out, err, calls)
			}
		})
	}
}

func TestSetupPrerequisiteRepositoryContextCannotComeFromInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	if _, err := tasks.Git(ctx, root, "init"); err != nil {
		t.Fatal(err)
	}
	setupWrite(t, root, "repo-tool.conf", "Required checkout configuration")
	setupWrite(t, root, "pkg/file.go", "task source")
	setupWrite(t, root, "AGENTS.md", "Normal selected checkout guidance")
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	repo := "github.com/o/r"
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "environment": []any{value.Map{"name": "repo-tool.conf", "kind": "file", "required": true, "skills": []any{"example:verify"}}}}}}); err != nil {
		t.Fatal(err)
	}
	paths := []string{"file.go"}
	request := Request{ID: "ordinary", Role: "repository-decision-verify", Invocation: config.Invocation{Skill: "example:verify", Options: value.Map{"bounded_context": true, "prerequisite_directory": root}}, Binding: &StageBinding{Paths: &paths}}
	sdk := SDKWorker{Config: loader, Directory: filepath.Join(root, "pkg"), Repository: repo, Provider: agents.Claude}
	_, prompt, err := sdk.Prepare(ctx, request)
	if err != nil || !strings.Contains(prompt, "Normal selected checkout guidance") {
		t.Fatal("ordinary Git-subdirectory prerequisite/guidance context changed", prompt, err)
	}
	// A role and invocation fields cannot give an ordinary SDK worker another
	// checkout's prerequisites or the investigator's source-disclosure exception.
	sdk.Directory = t.TempDir()
	if _, _, err := sdk.Prepare(ctx, request); err == nil || !strings.Contains(err.Error(), "repo-tool.conf") {
		t.Fatal("invocation forged controller prerequisite context", err)
	}
}
