package configlayout_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const requestID = "cfg-0123456789abcdef0123456789abcdef"

func fixture(t *testing.T) (storage.Locations, string) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	root, err := loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	return loc, filepath.Join(root, "configuration-history")
}

func TestBaselineReadAndLegacyAdmission(t *testing.T) {
	t.Parallel()
	loc, dir := fixture(t)
	l := config.Loader{Locations: loc}
	if _, err := l.Effective("dk-workflows:dk-ci", "github.com/o/r", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read created task history", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "admissions"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.ReadScope(""); err != nil {
		t.Fatal(err)
	}
	a := config.Admission{ID: "old", Domain: "settings", Expected: value.MustDigest(value.Map{}), Source: "user", Quote: "CI", Request: "Use CI", Patch: value.Map{"validation": value.Map{"broad_location": "ci"}}}
	if _, err := l.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + ".lock"); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryLockExclusion(t *testing.T) {
	t.Parallel()
	loc, dir := fixture(t)
	writer, err := configlayout.Write(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configlayout.Read(loc); !storage.LockHeld(err) {
		t.Fatal("read during upstream write", err)
	}
	writer()
	for range 2 {
		release, err := configlayout.Read(loc)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	if _, err := storage.TryLockExisting(dir + ".lock"); !storage.LockHeld(err) {
		t.Fatal("writer acquired during read", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := configlayout.Write(ctx, loc); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestUpgradeBarrierProtectsSettingsAndPreferences(t *testing.T) {
	t.Parallel()
	loc, dir := fixture(t)
	l := config.Loader{Locations: loc}
	prefs, err := preferences.New(loc, "", "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	row := value.Map{"id": requestID, "status": "prepared", "context": value.Map{}, "upgrade": value.Map{}, "layout_revision": 1}
	path := filepath.Join(dir, requestID+".json")
	if err := storage.Write(path, row); err != nil {
		t.Fatal(err)
	}
	blocked := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), requestID) {
			t.Fatalf("missing upgrade owner: %v", err)
		}
	}
	_, err = l.Effective("dk-workflows:dk-ci", "github.com/o/r", "", nil)
	blocked(err)
	_, err = l.Validation("", "", nil)
	blocked(err)
	_, err = prefs.List()
	blocked(err)
	_, err = prefs.Commit(t.Context(), value.Map{"repository": prefs.Repository, "revision": 0, "changes": value.Map{}})
	blocked(err)
	_, err = l.Admit(t.Context(), config.Admission{ID: "test", Domain: "settings", Expected: value.MustDigest(value.Map{}), Source: "user", Quote: "CI", Request: "Use CI", Patch: value.Map{"validation": value.Map{"broad_location": "ci"}}})
	blocked(err)
	if _, err := os.Stat(filepath.Dir(prefs.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("blocked access created settings", err)
	}
	for _, state := range []string{"applied", "cancelled"} {
		row["status"] = state
		if err := storage.Write(path, row); err != nil {
			t.Fatal(err)
		}
		if _, err := prefs.List(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoryDamageAndVersion(t *testing.T) {
	t.Parallel()
	loc, dir := fixture(t)
	path := filepath.Join(dir, requestID+".json")
	row := value.Map{"id": requestID, "status": "open", "context": value.Map{}}
	if err := storage.Write(path, row); err != nil {
		t.Fatal(err)
	}
	if _, err := configlayout.Write(t.Context(), loc); err == nil {
		t.Fatal("replaced missing upstream lock")
	}
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	release, err := configlayout.Read(loc)
	if err != nil {
		t.Fatal(err)
	}
	release()
	for _, bad := range []value.Map{{"layout_revision": 2}, {"layout_revision": "1"}, {"layout_revision": nil}, {"id": "wrong"}, {"context": false}, {"status": "unknown"}} {
		if err := storage.Write(path, value.Merge(row, bad)); err != nil {
			t.Fatal(err)
		}
		if _, err := configlayout.Read(loc); err == nil {
			t.Fatal("accepted damaged request", bad)
		}
	}
}
