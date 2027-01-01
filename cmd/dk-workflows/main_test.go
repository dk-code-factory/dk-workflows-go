package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const lifecycleDiagnosticMarker = "DK_WORKFLOWS_TEST_LIFECYCLE_DIAGNOSTIC"

func lifecycleDiagnosticHelper(ctx context.Context, root string, stalled bool) (*exec.Cmd, func()) {
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCLILifecycleDiagnosticPreservesCause$", "-test.timeout=8s")
	child.WaitDelay = 250 * time.Millisecond
	child.Env = append(os.Environ(), lifecycleDiagnosticMarker+"="+root, "PATH="+root+string(os.PathListSeparator)+os.Getenv("PATH"))
	if stalled {
		child.Env = append(child.Env, "DK_WORKFLOWS_TEST_STALLED_HELPER=1")
	}
	return child, isolateLifecycleHelper(child)
}

func TestCLILifecycleDiagnosticPreservesCause(t *testing.T) {
	t.Parallel()
	if root := os.Getenv(lifecycleDiagnosticMarker); root != "" {
		if os.Getenv("DK_WORKFLOWS_TEST_STALLED_HELPER") == "1" {
			descendant := exec.Command(os.Args[0], "-test.run=^TestCLILifecyclePipeHolder$", "-test.timeout=8s")
			descendant.Stdout, descendant.Stderr = os.Stdout, os.Stderr
			if err := descendant.Start(); err != nil {
				t.Fatal(err)
			}
			defer descendant.Process.Kill()
			time.Sleep(30 * time.Second)
			return
		}
		// Run the real CLI command boundary in an isolated process so a fake gh
		// cannot affect parallel tests or contact GitHub/native model providers.
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		err := command(ctx, []string{"run", "--repository", "github.com/o/r", "--pr", "https://github.com/o/r/pull/1", "--directory", filepath.Join(root, "checkout"), "--runtime", root, "--input", filepath.Join(root, "input.json")}, os.Stdout, os.Stderr, storage.Locations{Home: filepath.Join(root, "private")})
		if err == nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, err)
		return
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "checkout"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' '{\"number\":999}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	input := value.Map{"invocation": value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-ci"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}}
	if err := storage.Write(filepath.Join(root, "input.json"), input); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	child, cleanup := lifecycleDiagnosticHelper(ctx, root, false)
	defer cleanup()
	var output, diagnostics bytes.Buffer
	child.Stdout, child.Stderr = &output, &diagnostics
	if err := child.Run(); err != nil {
		t.Fatal(err, output.String(), diagnostics.String())
	}
	const cause = "GitHub PR identity disagrees with requested subject"
	if !strings.Contains(diagnostics.String(), "lifecycle_unavailable") || !strings.Contains(diagnostics.String(), cause) {
		t.Fatal("CLI hid lifecycle cause", diagnostics.String())
	}
	// The JSON outcome is the boundary consumed by plugin/native callers.
	// The helper test adds its PASS line after the command's complete JSON.
	text := output.String()
	end := strings.LastIndex(text, "}\n")
	if end < 0 {
		t.Fatal(text)
	}
	out, err := value.Object([]byte(text[:end+2]))
	if err != nil {
		t.Fatal(text, err)
	}
	rows := value.List(value.Obj(out["report"])["tasks"])
	if len(rows) != 1 || !strings.Contains(value.String(value.Obj(rows[0])["error"]), cause) || value.Obj(rows[0])["complete"] != false {
		t.Fatal("outcome hid lifecycle cause", out)
	}
}

func TestCLILifecyclePipeHolder(t *testing.T) {
	t.Parallel()
	if root := os.Getenv(lifecycleDiagnosticMarker); root != "" && os.Getenv("DK_WORKFLOWS_TEST_STALLED_HELPER") == "1" {
		if err := os.WriteFile(filepath.Join(root, "pipe-held"), []byte("ready"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
	}
}

func TestCLILifecycleStalledHelperHasLocalBound(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	child, cleanup := lifecycleDiagnosticHelper(ctx, root, true)
	defer cleanup()
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	readyDeadline := time.After(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "pipe-held")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("stalled descendant did not start", err, output.String())
		case <-readyDeadline:
			t.Fatal("stalled descendant did not report its inherited pipes")
		case <-time.After(10 * time.Millisecond):
		}
	}
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if err == nil || !errors.Is(ctx.Err(), context.Canceled) || child.ProcessState == nil {
			t.Fatal("stalled helper was not canceled and reaped", err, ctx.Err())
		}
		if time.Since(started) > 2*time.Second {
			t.Fatal("subprocess/pipe cleanup exceeded local bound")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled helper/descendant pipes outlived local cancellation bound")
	}
}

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
	saved := filepath.Join(t.TempDir(), "saved.json")
	if err := storage.Write(saved, m); err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(changes, value.Map{"revision": 1, "ids": []any{"one"}}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := command(t.Context(), []string{"preferences", "remove", "--repository", "remote:github.com/o/r", "--input", changes}, &out, &diagnostics, loc); err != nil {
		t.Fatal(err)
	}
	removed, err := value.Object(out.Bytes())
	if err != nil || value.Int(removed["revision"]) != 2 || len(value.List(removed["records"])) != 0 {
		t.Fatal(removed, err)
	}
	out.Reset()
	args := []string{"preferences", "render", "--input", saved}
	if err := command(t.Context(), args, &out, &diagnostics, loc); err != nil || !strings.Contains(out.String(), "Use explicit errors") {
		t.Fatal(out.String(), err)
	}
	if err := command(t.Context(), append(args, "--preference-id", "one"), &out, &diagnostics, loc); err == nil {
		t.Fatal("conflicting render sources")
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
