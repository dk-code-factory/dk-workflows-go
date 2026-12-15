package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestActionGateSourceCallbackAliasesGateBeforePhysicalEffect(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"physical-add", "logical-add", "movement", "modify", "rename-old", "rename-new", "associated-mismatch"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, request, _ := validationFixture(t, "local")
			for _, dir := range []string{"protected", "other", "docs"} {
				if err := os.Mkdir(filepath.Join(b.Directory, dir), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("protected", filepath.Join(b.Directory, "alias")); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"protected/old.go", "docs/old.go"} {
				if err := os.WriteFile(filepath.Join(b.Directory, name), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			change := policies.Change{Path: "alias/new.go", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}
			protected := "protected/new.go"
			switch kind {
			case "logical-add":
				protected = "alias/new.go"
			case "modify":
				change = policies.Change{Path: "alias/old.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}
				protected = "protected/old.go"
			case "rename-old":
				change = policies.Change{Path: "docs/new.go", PreviousPath: "alias/old.go", Kind: "rename", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}
				protected = "protected/old.go"
			case "rename-new":
				change = policies.Change{Path: "alias/new.go", PreviousPath: "docs/old.go", Kind: "rename", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}
			}
			p := policyFixture(t, b.Config.Locations, b.Repository, protected, false)
			if kind == "movement" {
				p.Bindings[0].Policy.Scope.Paths = append(p.Bindings[0].Policy.Scope.Paths, decisions.Selector{Kind: "file", Path: "other/new.go"})
			}
			if kind == "associated-mismatch" {
				p.Bindings[0].Policy.Scope.ChangeKinds = []string{"modify"}
				p.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
			}
			request.ID = tasks.ID()
			request.DecisionPolicies = p
			control := repairControl(t, b.Config.Locations, request.ID, p)
			if err := control.Admit(ctx, "alias-effect-controller"); err != nil {
				t.Fatal(err)
			}
			changes := []policies.Change{change}
			if kind == "associated-mismatch" {
				changes = append(changes, policies.Change{Path: "docs/old.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600})
			}
			calls := 0
			op := ValidationOperation{ID: "alias-source", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"alias"}, Changes: changes, Execute: func(context.Context) (value.Map, error) {
				calls++
				for _, effect := range changes {
					if effect.Kind == "rename" {
						if err := os.Rename(filepath.Join(b.Directory, effect.PreviousPath), filepath.Join(b.Directory, effect.Path)); err != nil {
							return nil, err
						}
					}
					if err := os.WriteFile(filepath.Join(b.Directory, effect.Path), []byte("new"), 0600); err != nil {
						return nil, err
					}
				}
				return value.Map{"exact": "applied"}, nil
			}}
			originalRecipe := validationRecipe(op)
			b.Operations = []ValidationOperation{op}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Lifecycle: control}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			run := validationTool(t, tools, "run_validation")
			result, err := runValidation(run, op.ID)
			if kind == "associated-mismatch" {
				if err != nil || calls != 1 || value.Obj(result)["exact"] != "applied" {
					t.Fatal("alias was misassociated with another effect kind", result, err, calls)
				}
				return
			}
			if err == nil || calls != 0 || !strings.Contains(err.Error(), "binding human gate") {
				t.Fatal("logical/physical policy ran after forbidden callback", kind, result, err, calls)
			}
			for _, name := range []string{"protected/new.go", "other/new.go", "docs/new.go"} {
				if _, err := os.Stat(filepath.Join(b.Directory, name)); !os.IsNotExist(err) {
					t.Fatal("forbidden effect already exists", name, err)
				}
			}
			bytes, _ := os.ReadFile(filepath.Join(b.Directory, "protected/old.go"))
			if string(bytes) != "old" {
				t.Fatal("forbidden old endpoint changed")
			}
			if permitActionQuestions(t, &r) != 1 {
				t.Fatal("missing exact sourced permission")
			}
			if kind == "movement" {
				if err = os.Remove(filepath.Join(b.Directory, "alias")); err != nil {
					t.Fatal(err)
				}
				if err = os.Symlink("other", filepath.Join(b.Directory, "alias")); err != nil {
					t.Fatal(err)
				}
				if _, err = runValidation(run, op.ID); err == nil || calls != 0 {
					t.Fatal("delivered alias route changed under old permit", err, calls)
				}
				tools, err = r.RepositoryTools(true, request)
				if err != nil {
					t.Fatal(err)
				}
				run = validationTool(t, tools, "run_validation")
				if _, err = runValidation(run, op.ID); err == nil || calls != 0 {
					t.Fatal("fresh delivery reused stale physical-route permit", err, calls)
				}
				if permitActionQuestions(t, &r) != 1 {
					t.Fatal("new physical route lacked a distinct exact question")
				}
			}
			result, err = runValidation(run, op.ID)
			if err != nil || calls != 1 || value.Obj(result)["exact"] != "applied" || value.Obj(result)["effect_uncertain"] == true {
				t.Fatal("compatible explicitly permitted alias did not complete cleanly", kind, result, err, calls)
			}
			if validationRecipe(op) != originalRecipe || op.Changes[0].Path != change.Path || len(op.Changes[0].Aliases) != 0 {
				t.Fatal("normalization replaced immutable declaration/recipe")
			}
			store, err := b.executionStore()
			if err != nil {
				t.Fatal(err)
			}
			status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			if err != nil || value.Obj(status["receipt"])["effect_uncertain"] != false {
				t.Fatal("compatible physical proof retained false uncertainty", status, err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{request.ID, op.ID})])
			intent := value.Obj(value.Obj(value.List(row["attempts"])[0])["intent"])
			if !value.Equal(intent["declared_changes"], value.Clone(changes)) || value.String(value.Obj(intent["routes"])[change.Path]) == "" || len(value.List(intent["physical_changes"])) != len(changes) {
				t.Fatal("lost declaration/route/physical attribution", intent)
			}
			gateChange := value.Obj(value.List(value.Obj(intent["action"])["changes"])[0])
			if len(value.List(gateChange["aliases"])) == 0 {
				t.Fatal("logical alias was not bound to its own physical effect", gateChange)
			}
		})
	}
}

func TestActionGateNestedSpecialModesDurablyPreventCallbackReplay(t *testing.T) {
	t.Parallel()
	for _, bit := range []os.FileMode{os.ModeSticky, os.ModeSetgid, os.ModeSetuid} {
		t.Run(fmt.Sprint(uint32(bit)), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, request, _ := validationFixture(t, "local")
			parent := filepath.Join(b.Directory, "parent")
			if err := os.Mkdir(parent, 0755); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(parent, 0755)
			// Owner-supported chmod is tested, with explicit platform readback. Unsupported
			// special bits are reported as such rather than claimed to have been tested.
			if err := os.Chmod(parent, 0755|bit); err != nil {
				t.Skipf("filesystem does not support requested directory special mode: %v", err)
			}
			probe, err := os.Stat(parent)
			if err != nil {
				t.Fatal(err)
			}
			if probe.Mode()&bit == 0 {
				t.Skip("filesystem does not retain requested directory special mode")
			}
			if err = os.Chmod(parent, 0755); err != nil {
				t.Fatal(err)
			}
			originalProject, err := projectInputTree(ctx, b.Directory)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			op := ValidationOperation{ID: "nested-special", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
				calls++
				if err := os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600); err != nil {
					return nil, err
				}
				return value.Map{"exact_file": "applied"}, os.Chmod(parent, 0755|bit)
			}}
			recipe := validationRecipe(op)
			b.Operations = []ValidationOperation{op}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
				t.Fatal("nested special mode falsely recorded clean", result, err, calls)
			}
			info, err := os.Stat(parent)
			if err != nil || info.Mode()&bit == 0 {
				t.Fatal("observed mode was rolled back", info, err)
			}
			bytes, _ := os.ReadFile(filepath.Join(b.Directory, "regression_test.go"))
			if string(bytes) != "new" {
				t.Fatal("observed bytes were rolled back")
			}
			store, err := b.executionStore()
			if err != nil {
				t.Fatal(err)
			}
			status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			if err != nil || value.Obj(status["receipt"])["effect_uncertain"] != true {
				t.Fatal("special-mode uncertainty was not durable", status, err)
			}
			if err = os.Chmod(parent, 0755); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
				t.Fatal(err)
			}
			restoredProject, err := projectInputTree(ctx, b.Directory)
			if err != nil || !value.Equal(originalProject, restoredProject) || recipe != validationRecipe(op) {
				t.Fatal("historical project capture or recipe changed", err)
			}
			tools, err = r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
				t.Fatal("special mode effect replayed after restoration", err, calls)
			}
			again, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			if err != nil || !value.Equal(status, again) {
				t.Fatal("uncertain original receipt changed", again, err)
			}
		})
	}
}

func TestActionGateNewParentSpecialModeIsNotOrdinaryCreation(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "local")
	parent := filepath.Join(b.Directory, "new")
	probe := filepath.Join(b.Directory, "mode-probe")
	if err := os.Mkdir(probe, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(probe) })
	if err := os.Chmod(probe, 0755|os.ModeSticky); err != nil {
		t.Skipf("filesystem does not support sticky directory mode: %v", err)
	}
	info, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSticky == 0 {
		t.Skip("filesystem does not retain sticky directory mode")
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	calls := 0
	op := ValidationOperation{ID: "new-special-parent", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "new/file.go", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
		calls++
		if err := os.Mkdir(parent, 0755); err != nil {
			return nil, err
		}
		if err := os.Chmod(parent, 0755|os.ModeSticky); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(filepath.Join(parent, "file.go"), []byte("new"), 0600)
	}}
	b.Operations = []ValidationOperation{op}
	r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
	if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
		t.Fatal("new parent special bits passed ordinary 0755 contract", result, err, calls)
	}
}

func TestActionGatePreservesExistingSpecialDirectoryMode(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "local")
	parent := filepath.Join(b.Directory, "existing-special")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0755)
	if err := os.Chmod(parent, 0755|os.ModeSticky); err != nil {
		t.Skipf("filesystem does not support sticky directory mode: %v", err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSticky == 0 {
		t.Skip("filesystem does not retain sticky directory mode")
	}
	calls := 0
	op := ValidationOperation{ID: "unchanged-special", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
		calls++
		return value.Map{"exact": true}, os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600)
	}}
	b.Operations = []ValidationOperation{op}
	r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
	if err != nil || calls != 1 || value.Obj(result)["exact"] != true {
		t.Fatal("unchanged foreign special mode prevented exact file effect", result, err, calls)
	}
	info, err = os.Stat(parent)
	if err != nil || info.Mode()&os.ModeSticky == 0 {
		t.Fatal("existing special directory mode was changed", info, err)
	}
}
