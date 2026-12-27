package workflow

import (
	"context"
	"debug/macho"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationRefreshCancellationInvalidatesIncompleteBatch(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "local")
	b.GoTests = true
	r := Runtime{Validation: b, Directory: b.Directory}
	tools, _, err := r.validationTools(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	refresh := validationTool(t, tools, "refresh_validation")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = config.WithSetupWorkObserver(ctx, func(w config.SetupWork) {
		if w.Projections > 0 {
			cancel()
		}
	})
	got, err := refresh.Execute(ctx, []byte("{}"))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	status, err := validationTool(t, tools, "validation_policy").Execute(t.Context(), []byte("{}"))
	if err != nil || !value.Equal(status, got) || value.Obj(status)["available"] != false {
		t.Fatal(status, err)
	}
	for _, op := range b.Operations {
		if value.Obj(value.Obj(status)["validation_unavailable"])[op.ID] != context.Canceled.Error() {
			t.Fatal("missing diagnostic", op.ID, status)
		}
	}
	got, err = refresh.Execute(t.Context(), []byte("{}"))
	if err != nil || value.Obj(got)["available"] != true || len(value.Obj(value.Obj(got)["validation_unavailable"])) != 0 {
		t.Fatal(got, err)
	}
}

func TestValidationCaptureRequiresCurrentBroadPermission(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "local")
	r := Runtime{Validation: b, Directory: b.Directory}
	request.Inputs = value.Map{"operation": string(BroadSuite)}
	first, err := r.captureValidation(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	path, err := b.Config.ScopePath(b.Repository)
	if err != nil {
		t.Fatal(err)
	}
	selection := []any{value.Map{"path": "regression_test.go", "name": "TestRegression"}}
	if err = storage.Write(path, value.Map{"validation": value.Map{"targeted_tests": selection}}); err != nil {
		t.Fatal(err)
	}
	if _, err = r.captureValidation(t.Context(), request); err == nil || !strings.Contains(err.Error(), "selected test policy changed") {
		t.Fatal("broad fallback reused after targeted selection changed", err)
	}
	if err = storage.Write(path, value.Map{"validation": value.Map{"constraints": []any{"no_local_broad"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = r.captureValidation(t.Context(), request); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("stale policy captured", err)
	}
	request.Inputs["operation"] = string(TargetedTest)
	if _, err = r.captureValidation(t.Context(), request); err != nil {
		t.Fatal("targeted access revoked", err)
	}
	request.Inputs["operation"] = string(BroadSuite)
	profile, err := b.Config.Validation(b.Repository, "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	request.ValidationProfile = &profile
	if _, err = r.captureValidation(t.Context(), request); err == nil {
		t.Fatal("prohibited local suite captured")
	}
	if err = storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}}); err != nil {
		t.Fatal(err)
	}
	profile, err = b.Config.Validation(b.Repository, "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := r.captureValidation(t.Context(), request)
	if err != nil || updated.Fingerprint == first.Fingerprint {
		t.Fatal("new governing policy omitted from capture", err)
	}
}

func TestValidationWriteLocksBeforeSetupChecks(t *testing.T) {
	t.Parallel()
	b, request, _ := validationFixture(t, "local")
	op := b.Operations[1]
	op.Effect = ValidationSourceWrite
	op.Changes = []policies.Change{{Path: "new.go", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}}
	op.Execute = func(context.Context) (value.Map, error) {
		return value.Map{}, os.WriteFile(filepath.Join(b.Directory, "new.go"), []byte("new"), 0600)
	}
	b.Operations = []ValidationOperation{op}
	tools, err := b.Tools(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := repositoryEditLock(filepath.Join(b.Directory, ".source-effect"))
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	ctx := config.WithSetupWorkObserver(t.Context(), func(w config.SetupWork) {
		if w.Discoveries == 0 || checked {
			return
		}
		checked = true
		unlock, err := storage.TryLock(lock)
		if err == nil {
			unlock()
		}
		if !storage.LockHeld(err) {
			t.Errorf("setup checked outside edit lock: %v", err)
		}
	})
	_, err = validationTool(t, tools, "run_validation").Execute(ctx, []byte(`{"operation":"`+op.ID+`"}`))
	if err != nil || !checked {
		t.Fatal(checked, err)
	}
}

func TestUniversalMachOToolRequiresExecutableImages(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tool")
	for _, kind := range []macho.Type{macho.TypeExec, macho.TypeObj} {
		var data []byte
		for _, word := range []uint32{macho.MagicFat, 2, uint32(macho.CpuAmd64), 0, 48, 32, 0, uint32(macho.CpuArm64), 0, 80, 32, 0} {
			data = binary.BigEndian.AppendUint32(data, word)
		}
		for _, cpu := range []macho.Cpu{macho.CpuAmd64, macho.CpuArm64} {
			for _, word := range []uint32{macho.Magic64, uint32(cpu), 0, uint32(kind), 0, 0, 0, 0} {
				data = binary.LittleEndian.AppendUint32(data, word)
			}
		}
		if err := os.WriteFile(path, data, 0700); err != nil {
			t.Fatal(err)
		}
		identity, err := projectToolIdentity(t.Context(), path)
		if kind == macho.TypeExec && (err != nil || identity["sha256"] != value.Hash(data)) || kind != macho.TypeExec && err == nil {
			t.Fatal(kind, identity, err)
		}
	}
}

func TestGoResourceAndIncludeContextLimits(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{false, true} {
		visits := goResourceVisits{files: map[[2]string]bool{}, contexts: map[[3]string]bool{}}
		limit := 4096
		if shared {
			limit = 8192
		}
		for i := 0; i <= limit; i++ {
			base := strconv.Itoa(i)
			name := base + "/file.h"
			if shared {
				name = "common.h"
			}
			fresh, err := visits.visit("module", name, base)
			if i == limit {
				if err == nil {
					t.Fatal("limit not enforced", limit)
				}
			} else if err != nil || !fresh {
				t.Fatal(i, err)
			}
		}
	}
}

func TestAssessmentBindsAliasWithoutDuplicatingWrite(t *testing.T) {
	t.Parallel()
	r, request := repair5AliasFixture(t, false)
	content := strings.Repeat("a", 32<<10)
	calls := 0
	assessmentWorker(r, func(_ Request, inputs value.Map) error {
		calls++
		changes := value.List(value.Obj(inputs["action"])["changes"])
		if len(changes) != 1 || value.Obj(changes[0])["path"] != "aliasB/file.go" || !value.Equal(value.Obj(changes[0])["aliases"], []string{"protected/file.go"}) || !value.Equal(inputs["proposed_changes"], value.Map{"aliasB/file.go": content}) {
			return errors.New("wrong write projection")
		}
		return nil
	}, false)
	if _, err := r.AssessWrite(t.Context(), request, "aliasB/file.go", content, value.Hash([]byte("old")), "user-gate", false); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
	if _, err := r.AssessWrite(t.Context(), request, "aliasB/file.go", content+"a", value.Hash([]byte("old")), "user-gate", false); err == nil || calls != 1 {
		t.Fatal("oversized proposal reached worker", calls, err)
	}
}

func TestValidationPolicyReportsOriginalDevelopmentRoute(t *testing.T) {
	t.Parallel()
	for _, options := range []*config.ValidationOptions{{BroadLocation: "ci"}, {BroadLocation: "local", Constraints: []string{"no_local_broad"}}} {
		b, request, _ := validationFixture(t, "local")
		b.GoTests = true
		original, err := b.Config.Validation(b.Repository, "", options)
		if err != nil {
			t.Fatal(err)
		}
		request.development = &developmentAuthority{
			ID:       "original",
			Original: plugin.Input{SelectedValidation: &original, Validation: options},
			Resolver: policies.Resolver{Repository: b.Repository, Locations: b.Config.Locations, Directory: b.Directory},
			Current:  func(context.Context) error { return nil },
		}
		r := Runtime{Directory: b.Directory, Validation: b}
		tools, _, err := r.validationTools(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"validation_policy", "refresh_validation"} {
			raw, err := validationTool(t, tools, name).Execute(t.Context(), []byte("{}"))
			status := value.Obj(raw)
			if err != nil || status["broad_validation"] != "ci" || !value.Equal(status["development_authority"], request.development.payload()) {
				t.Fatal(name, status, err)
			}
		}
		if _, err = runValidation(validationTool(t, tools, "run_validation"), string(BroadSuite)); err == nil {
			t.Fatal("original broad policy lost")
		}
	}
}

func TestValidationRenameAndReplacementAreOrderIndependent(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"swap", "recreate", "reversed", "occupied"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			b, request, _ := validationFixture(t, "local")
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Validation: b}
			path := func(name string) string { return filepath.Join(b.Directory, name) }
			write := func(name, content string) error { return os.WriteFile(path(name), []byte(content), 0600) }
			hash := func(s string) string { return value.Hash([]byte(s)) }
			if err := write("a", "first"); err != nil {
				t.Fatal(err)
			}
			if scenario == "swap" || scenario == "occupied" {
				if err := write("b", "second"); err != nil {
					t.Fatal(err)
				}
			}
			move := policies.Change{Kind: "rename", Path: "b", PreviousPath: "a", Before: hash("first"), After: hash("first"), BeforeMode: 0600, AfterMode: 0600}
			replace := policies.Change{Kind: "add", Path: "a", After: hash("second"), AfterMode: 0600}
			if scenario == "swap" {
				replace.Kind, replace.PreviousPath, replace.Before, replace.BeforeMode = "rename", "b", hash("second"), 0600
			}
			op := b.Operations[1]
			op.Effect = ValidationSourceWrite
			op.Changes = []policies.Change{move, replace}
			if scenario == "reversed" {
				op.Changes = []policies.Change{replace, move}
			}
			called := false
			op.Execute = func(context.Context) (value.Map, error) {
				called = true
				return value.Map{}, errors.Join(write("b", "first"), write("a", "second"))
			}
			b.Operations = []ValidationOperation{op}
			action := policies.Action{Boundary: "apply", Changes: op.Changes, Evidence: hash("plan")}
			verify, err := prepareActionTransition(t.Context(), r.bindActionGate(request, t.Context()), action)
			if err != nil {
				t.Fatal(err)
			}
			tools, err := b.Tools(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			if scenario == "occupied" {
				if err == nil || called || !strings.Contains(err.Error(), "foreign source") {
					t.Fatal("occupied target overwritten", err)
				}
				return
			}
			if err != nil || !called {
				t.Fatal(result, err)
			}
			if err = verify(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = write("a", "foreign"); err != nil {
				t.Fatal(err)
			}
			if err = verify(t.Context()); err == nil {
				t.Fatal("unplanned postimage accepted")
			}
		})
	}
}
