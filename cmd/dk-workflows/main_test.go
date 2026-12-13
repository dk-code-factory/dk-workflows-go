package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCLIRejectsUncanonicalizableNumbersBeforeProcessingInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
		args        []string
	}{
		{"publication expected", `{"expected":{"value":1e9999},"approved":{}}`, []string{"publication", "prepare", "--kind", "edit-pr", "--pr", "https://github.com/o/r/pull/1"}},
		{"publication approved", `{"expected":{},"approved":{"value":1e9999}}`, []string{"publication", "prepare", "--kind", "edit-pr", "--pr", "https://github.com/o/r/pull/1"}},
		{"preference preparation", `{"upsert":1e400}`, []string{"preferences", "prepare", "--repository", "remote:github.com/o/r"}},
		{"preference handoff", `{"paths":[],"condition_context":{"value":1e400}}`, []string{"preferences", "handoff", "--repository", "remote:github.com/o/r"}},
		{"invocation", `{"invocation":{"skill":"dk-workflows:dk-ci","options":{"timeout_seconds":1e400}}}`, []string{"run", "--runtime", t.TempDir()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := filepath.Join(t.TempDir(), "input.json")
			if err := os.WriteFile(input, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			var out, diagnostics bytes.Buffer
			err := command(context.Background(), append(tc.args, "--input", input), &out, &diagnostics, storage.Locations{Home: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), "invalid JSON number") {
				t.Fatalf("expected numeric input error, got %v", err)
			}
			if out.Len() != 0 {
				t.Fatalf("produced output for rejected input: %s", out.String())
			}
		})
	}
}

func TestCLIReadsDefaultsWithoutCreatingPrivateState(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	loc := storage.Locations{Home: home}
	var out, diagnostics bytes.Buffer
	if e := command(context.Background(), []string{"config", "--skill", "dk-workflows:dk-ci"}, &out, &diagnostics, loc); e != nil {
		t.Fatal(e, diagnostics.String())
	}
	m, e := value.Object(out.Bytes())
	if e != nil || value.Int(value.Obj(m["options"])["timeout_seconds"]) != 1800 {
		t.Fatal(m, e)
	}
	entries, e := os.ReadDir(home)
	if e != nil || len(entries) != 0 {
		t.Fatal("read-only command created state", entries, e)
	}
}
func TestCLIReopensPreferenceProposalAcrossCommands(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	loc := storage.Locations{Home: home}
	changes := filepath.Join(t.TempDir(), "changes.json")
	if e := storage.Write(changes, value.Map{"upsert": []any{value.Map{"id": "one", "owner": value.Map{"type": "user"}, "prompt": "Use explicit errors", "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "."}}}}}}); e != nil {
		t.Fatal(e)
	}
	var out, diagnostics bytes.Buffer
	if e := command(context.Background(), []string{"preferences", "prepare", "--repository", "remote:github.com/o/r", "--input", changes}, &out, &diagnostics, loc); e != nil {
		t.Fatal(e)
	}
	proposal := filepath.Join(t.TempDir(), "proposal.json")
	if e := os.WriteFile(proposal, out.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	out.Reset()
	if e := command(context.Background(), []string{"preferences", "commit", "--repository", "remote:github.com/o/r", "--input", proposal}, &out, &diagnostics, loc); e != nil {
		t.Fatal(e)
	}
	m, e := value.Object(out.Bytes())
	if e != nil || value.Int(m["revision"]) != 1 {
		t.Fatal(m, e)
	}
}

func TestPreferencesInferRemoteAndPRRepositoryIdentity(t *testing.T) {
	t.Parallel()
	checkout := t.TempDir()
	for _, args := range [][]string{{"init", checkout}, {"-C", checkout, "remote", "add", "origin", "git@github.com:Owner/Repo.git"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(string(output), err)
		}
	}
	loc := storage.Locations{Home: t.TempDir()}
	for _, extra := range [][]string{nil, {"--pr", "https://github.com/Other/Project/pull/1"}, {"--repository", "remote:github.com/owner/repo"}} {
		args := append([]string{"preferences", "resolve", "--directory", checkout}, extra...)
		input := filepath.Join(t.TempDir(), "paths.json")
		if err := storage.Write(input, value.Map{"paths": []any{}}); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--input", input)
		var out, diagnostics bytes.Buffer
		if err := command(context.Background(), args, &out, &diagnostics, loc); err != nil {
			t.Fatal(err)
		}
		result, err := value.Object(out.Bytes())
		want := "remote:github.com/owner/repo"
		if len(extra) > 0 && extra[0] == "--pr" {
			want = "remote:github.com/other/project"
		}
		if err != nil || result["repository"] != want {
			t.Fatal(result, err)
		}
	}
}
