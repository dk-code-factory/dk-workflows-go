package ci

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const actionGoPrelude = "\ufeff2026-01-01T00:00:00.0000000Z ##[group]Run go test -json ./...\n" +
	"2026-01-01T00:00:00.0000001Z \x1b[36;1mgo test -json ./...\x1b[0m\n" +
	"2026-01-01T00:00:00.0000002Z shell: /usr/bin/bash -e {0}\n" +
	"2026-01-01T00:00:00.0000003Z env:\n" +
	"2026-01-01T00:00:00.0000004Z    GOTOOLCHAIN: auto\n" +
	"2026-01-01T00:00:00.0000005Z ##[endgroup]\n"

const failedGoEvents = `{"Action":"start","Package":"repo/pkg"}
{"Action":"run","Package":"repo/pkg","Test":"TestCase"}
{"Action":"run","Package":"repo/pkg","Test":"TestCase/fast"}
{"Action":"output","Package":"repo/pkg","Test":"TestCase/fast","Output":"    x_test.go:3: timed out\n"}
{"Action":"output","Package":"repo/pkg","Test":"TestCase/fast","Output":"    --- FAIL: TestCase/fast (0.00s)\n"}
{"Action":"fail","Package":"repo/pkg","Test":"TestCase/fast"}
{"Action":"output","Package":"repo/pkg","Test":"TestCase","Output":"--- FAIL: TestCase (0.01s)\n"}
{"Action":"fail","Package":"repo/pkg","Test":"TestCase"}
{"Action":"output","Package":"repo/pkg","Output":"FAIL\n"}
{"Action":"output","Package":"repo/pkg","Output":"FAIL\trepo/pkg\t0.033s\n"}
{"Action":"fail","Package":"repo/pkg"}
##[error]Process completed with exit code 1.
`

func TestFlakeStepTestsAttributesLeafFailures(t *testing.T) {
	t.Parallel()
	tests, err := FlakeStepTests([]byte(actionGoPrelude+failedGoEvents), "failure")
	if err != nil || len(tests) != 1 || tests[0].Test != "repo/pkg::TestCase/fast" || tests[0].Outcome != "fail" ||
		tests[0].Signature != value.MustDigest([]string{"    x_test.go:3: timed out"}) {
		t.Fatal(tests, err)
	}
}

func TestFlakeStepTestsRefusesIncompleteOrNonTestFailures(t *testing.T) {
	t.Parallel()
	long := actionGoPrelude + failedGoEvents
	for name, log := range map[string]string{
		"additional command": strings.Replace(long, "shell: /usr/bin/bash", "exit 1\nshell: /usr/bin/bash", 1),
		"compound command":   strings.ReplaceAll(long, "go test -json ./...", "go test -json ./... || exit 1"),
		"hidden executor":    strings.ReplaceAll(long, "go test -json ./...", "go test -json -exec wrapper ./..."),
		"truncated":          strings.Split(long, `{"Action":"fail","Package":"repo/pkg"}`)[0],
		"aggregate exit":     actionGoPrelude + `{"Package":"repo/pkg","Action":"fail"}`,
		"package crash":      strings.Replace(long, `{"Action":"output","Package":"repo/pkg","Output":"FAIL\n"}`, `{"Action":"output","Package":"repo/pkg","Output":"fatal runtime error\n"}`, 1),
		"go build":           long + `{"Action":"build-fail","ImportPath":"other"}`,
		"unrelated output":   long + "another check failed",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := FlakeStepTests([]byte(log), "failure"); err == nil {
				t.Fatal("unsupported log was accepted")
			}
		})
	}
}
