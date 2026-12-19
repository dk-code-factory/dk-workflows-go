package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSuggestionCLIInspectionAndMissingSessionDismissal(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	t.Setenv("DK_WORKFLOWS_GITHUB_WEB_COOKIE", "")
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	responses := map[string]value.Map{
		"repos/o/r/pulls/1":                   {"number": 1, "html_url": pr, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": base, "ref": "main", "repo": value.Map{"full_name": "o/r"}}},
		"repos/o/r/git/ref/heads/topic":       {"object": value.Map{"sha": head}},
		"repos/o/r/git/ref/heads/main":        {"object": value.Map{"sha": base}},
		"repos/o/r/pulls/comments/4902140698": {"id": 4902140698, "html_url": pr + "#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/o/r/pulls/1", "user": value.Map{"login": "github-code-quality[bot]"}, "body": "Return a consistent tuple.", "updated_at": "2026-12-13T03:52:06Z", "path": "tests/integration/_schema.py", "commit_id": head, "side": "RIGHT", "line": 35},
	}
	// This shim accepts only the fixture reads. It cannot fall through to
	// the user's gh installation or perform authenticated external operations.
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\n[ \"$1\" = api ] && [ \"$4\" = --method ] && [ \"$5\" = GET ] || exit 91\ncase \"$6\" in\n")
	for route, response := range responses {
		data, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		script.WriteString(route + ") printf '%s\\n' '" + string(data) + "' ;;\n")
	}
	script.WriteString("*) exit 92 ;;\nesac\n")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	input := filepath.Join(t.TempDir(), "selection.json")
	if err := storage.Write(input, value.Map{"comment_id": 4902140698}); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	args := []string{"suggestion", "inspect", "--pr", pr, "--directory", directory, "--input", input}
	if err := command(context.Background(), args, &out, &diagnostics, loc); err != nil {
		t.Fatal(err, diagnostics.String())
	}
	snapshot, err := value.Object(out.Bytes())
	if err != nil || snapshot["head"] != head || !value.Text(snapshot["source_hash"]) {
		t.Fatal(snapshot, err)
	}
	if err := storage.Write(input, value.Map{"comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "The return tuple contract intentionally permits both lengths."}); err != nil {
		t.Fatal(err)
	}
	args[1] = "dismiss"
	out.Reset()
	if err := command(context.Background(), args, &out, &diagnostics, loc); err != nil {
		t.Fatal(err)
	}
	result, err := value.Object(out.Bytes())
	if err != nil || result["status"] != "web_session_required" || result["dismissed"] != false {
		t.Fatal(result, err)
	}
	entries, err := os.ReadDir(loc.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal("read-only suggestion actions created state", entries, err)
	}
}
