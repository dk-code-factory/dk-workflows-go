package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestObservationSubject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, row := range []struct{ pr, repo, env, host, want string }{
		{"02", "O/R", "", "", "github.com/o/r"},
		{"2", "", "o/r", "git.example.com", "git.example.com/o/r"},
		{"https://github.com/O/R/pull/2", "", "other/project", "", "github.com/o/r"},
		{"https://github.com/o/r/pull/2", "github.com/x/y", "", "", ""},
		{"2", "", "", "", ""},
		{"0", "o/r", "", "", ""},
	} {
		repo, pr, _, err := observationSubject(t.Context(), dir, row.repo, row.pr, "", row.env, row.host)
		if row.want == "" {
			if err == nil {
				t.Fatal(row)
			}
			continue
		}
		if err != nil || repo != row.want || pr != "https://"+repo+"/pull/2" {
			t.Fatal(row, repo, pr, err)
		}
	}
}

func TestWaitCommandContract(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	bin := t.TempDir()
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	script := `#!/bin/sh
set -eu
[ "$1" = api ] && [ "$4" = --method ] && [ "$5" = GET ] || exit 91
case "$6" in
repos/o/r/pulls/1) printf '%s\n' '{"number":1,"html_url":"https://github.com/o/r/pull/1","state":"open","draft":false,"merged":false,"user":{"id":7},"head":{"sha":"` + head + `","ref":"topic","repo":{"full_name":"o/r"}},"base":{"sha":"` + base + `","ref":"main","repo":{"full_name":"o/r"}}}' ;;
repos/o/r/git/ref/heads/topic) echo '{"object":{"sha":"` + head + `"}}' ;;
repos/o/r/git/ref/heads/main) echo '{"object":{"sha":"` + base + `"}}' ;;
*/check-runs*) echo '{"total_count":1,"check_runs":[{"id":11,"head_sha":"` + head + `","name":"build","status":"completed","conclusion":"'"$TEST_CHECK"'"}]}' ;;
*/status*) echo '{"total_count":0,"statuses":[]}' ;;
*) exit 92 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		mode, head, result string
		code               int
	}{
		{"success", head, "success", 0}, {"skipped", head, "success", 0}, {"failure", head, "failure", 1}, {"success", base, "head_changed", 1}, {"unknown", head, "error", 2}, {"success", "short", "error", 2}, {"invalid flag", head, "error", 2},
	} {
		t.Setenv("TEST_CHECK", tc.mode)
		args := []string{"ci", "wait", "--repo", "o/r", "--pr", "1", "--head", tc.head, "--directory", t.TempDir()}
		if tc.mode == "invalid flag" {
			args = append(args, "--invalid")
		}
		var out, log bytes.Buffer
		err := runCLI(t.Context(), args, &out, &log, storage.Locations{Home: t.TempDir()}, false)
		if cliExitCode(args, err) != tc.code {
			t.Fatal(tc, err, out.String(), log.String())
		}
		if tc.code == 2 {
			data, e := value.Object(log.Bytes())
			if e != nil || out.Len() != 0 || data["result"] != "error" || !value.Text(data["message"]) {
				t.Fatal(tc, err, out.String(), log.String())
			}
			continue
		}
		decision, e := value.Object(out.Bytes())
		if e != nil || decision["result"] != tc.result || tc.mode == "skipped" && decision["ready"] != false {
			t.Fatal(tc, err, out.String(), log.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
			if line != "" {
				if _, err := value.Object([]byte(line)); err != nil {
					t.Fatal(tc, line, err)
				}
			}
		}
	}
}
