package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationManagedAdmissionRejectsBeforeNativeContextInspection(t *testing.T) {
	const key = "DK_VALIDATION_MANAGED_PREFLIGHT_FIXTURE"
	if path := os.Getenv(key); path != "" {
		var fixture struct{ Home, Source, Marker string }
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		m, err := New(context.Background(), storage.Locations{Home: fixture.Home}, func(context.Context, string, Input) (value.Map, error) {
			t.Fatal("rejected request executed runner")
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.Close(ctx); err != nil {
				t.Error(err)
			}
		})
		if _, err = m.Start(context.Background(), Input{Skill: "dk-workflows:dk-code-simplify", Directory: fixture.Source, ManagedWorkspace: true}); err == nil || !strings.Contains(err.Error(), "ambient Git routing") {
			t.Fatal("managed override was admitted", err)
		}
		if _, err = os.Stat(fixture.Marker); !os.IsNotExist(err) {
			t.Fatal("native Git context inspection occurred before managed environment rejection", err)
		}
		return
	}
	t.Parallel()
	source := pluginWorkspaceSource(t)
	loc := storage.Locations{Home: t.TempDir()}
	if err := os.WriteFile(filepath.Join(source, "tracked"), []byte("preserve dirty source"), 0600); err != nil {
		t.Fatal(err)
	}
	pluginGit(t, source, "add", "tracked")
	indexPath := filepath.Join(source, ".git", "index")
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	w, err := gitstate.PrepareWorkspace(context.Background(), loc, id, source, value.MustDigest("existing authority"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, _ := loc.Path("tasks")
	ledger := filepath.Join(state, "managed-workspaces", id, "workspace.json")
	ledgerBefore, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	fixtureDir := t.TempDir()
	marker := filepath.Join(fixtureDir, "git-inspected")
	if err = os.WriteFile(filepath.Join(fixtureDir, "git"), []byte("#!/bin/sh\nprintf inspected > \"$DK_VALIDATION_GIT_MARKER\"\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "fixture.json")
	if err = storage.Write(fixture, value.Map{"Home": loc.Home, "Source": source, "Marker": marker}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestValidationManagedAdmissionRejectsBeforeNativeContextInspection$", "-test.timeout=10s")
	child.Env = append(os.Environ(), key+"="+fixture, "GIT_INDEX_FILE="+indexPath, "PATH="+fixtureDir+string(os.PathListSeparator)+os.Getenv("PATH"), "DK_VALIDATION_GIT_MARKER="+marker)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("managed preflight regression: %v\n%s", err, output)
	}
	for path, before := range map[string][]byte{indexPath: indexBefore, ledger: ledgerBefore, filepath.Join(source, "tracked"): []byte("preserve dirty source")} {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("managed rejection changed source/index/ledger", path, err)
		}
	}
}
