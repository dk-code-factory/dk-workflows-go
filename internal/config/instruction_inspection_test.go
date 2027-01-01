package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInstructionInspection(t *testing.T) {
	t.Parallel()
	ctx, l, dir, repo := t.Context(), loader(t), t.TempDir(), "github.com/o/r"
	setupFile(t, dir, "AGENTS.md", "excluded secret")
	setupFile(t, dir, "src/CONTRIBUTING.md", "guide")
	setupFile(t, dir, "notes.txt", "custom")
	path, _ := l.admissionPath(repo, "instruction-sources")
	if err := storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{"AGENTS.md"}}}); err != nil {
		t.Fatal(err)
	}
	before, err := l.TaskGuidance(ctx, dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	index, err := l.Instructions(ctx, dir, repo, "", false)
	if err != nil || strings.Contains(fmt.Sprint(index), "excluded secret") {
		t.Fatal(index, err)
	}
	selected, err := l.Instructions(ctx, dir, repo, "src/CONTRIBUTING.md", false)
	if err != nil || selected["adopted"] != true || selected["text"] != "guide" {
		t.Fatal(selected, err)
	}
	for _, name := range []string{"AGENTS.md", "notes.txt"} {
		if _, err := l.Instructions(ctx, dir, repo, name, false); err == nil {
			t.Fatal(name)
		}
		item, err := l.Instructions(ctx, dir, repo, name, true)
		if err != nil || item["adopted"] != false {
			t.Fatal(item, err)
		}
	}
	if err = os.Symlink(filepath.Join(dir, "notes.txt"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", "link", "src/../AGENTS.md", "missing"} {
		if _, err := l.Instructions(ctx, dir, repo, path, true); err == nil {
			t.Fatal(path)
		}
	}
	after, err := l.TaskGuidance(ctx, dir, repo)
	if err != nil || !value.Equal(before, after) {
		t.Fatal(after, err)
	}
}

func TestInstructionSelectionReadiness(t *testing.T) {
	t.Parallel()
	ctx, l, dir, repo := t.Context(), loader(t), t.TempDir(), "github.com/o/r"
	setupFile(t, dir, "AGENTS.md", "guide")
	path, err := l.admissionPath(repo, "instruction-sources")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "all", "include": []any{"team.txt"}, "exclude": []any{}}}); err != nil {
		t.Fatal(err)
	}
	report, err := l.Instructions(ctx, dir, repo, "", false)
	if err != nil || report["status"] != "blocked" || report["complete"] != false {
		t.Fatal(report, err)
	}
	for _, discovery := range []bool{true, false} {
		if _, err := l.Instructions(ctx, dir, repo, "AGENTS.md", discovery); err == nil || !strings.Contains(err.Error(), "team.txt") {
			t.Fatal(err)
		}
	}
	report, err = l.Instructions(ctx, dir, "github.com/o/other", "", false)
	if err != nil || report["status"] != "ready" {
		t.Fatal(report, err)
	}
	setupFile(t, dir, "team.txt", "team")
	report, err = l.Instructions(ctx, dir, repo, "", false)
	if err != nil || report["status"] != "ready" || report["initialized"] != true {
		t.Fatal(report, err)
	}
	item, err := l.Instructions(ctx, dir, repo, "team.txt", false)
	if err != nil || item["adopted"] != true || item["text"] != "team" {
		t.Fatal(item, err)
	}
}
