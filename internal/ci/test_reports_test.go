package ci

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const junitExample = `<testsuite tests="2" failures="1" errors="0"><testcase classname="api" name="a"><failure message="late">details</failure></testcase><testcase classname="api" name="b"/></testsuite>`
const pytestExample = "FAILED tests/test_api.py::test_retry - AssertionError: response was late\n================ 1 failed in 0.10s ================"
const jestExample = `{"numTotalTestSuites":1,"numTotalTests":1,"numFailedTests":1,"numPassedTests":0,"wasInterrupted":false,"testResults":[{"name":"a.test.js","assertionResults":[{"fullName":"suite retries","status":"failed","failureMessages":["late"]}]}]}`
const jestConsole = `FAIL tests/retry.test.js
  retry
    ✕ responds in time (4 ms)

  ● retry › responds in time

    Expected: 200
    Received: 504

Test Suites: 1 failed, 1 total
Tests:       1 failed, 1 total
Snapshots:   0 total
Time:        0.4 s
Ran all test suites.
##[error]Process completed with exit code 1.`
const goStream = `{"Action":"output","Package":"p","Test":"T","Output":"late"}
{"Action":"fail","Package":"p","Test":"T"}
{"Action":"fail","Package":"p"}
##[error]Process completed with exit code 1.`

func TestNamedStepReports(t *testing.T) {
	t.Parallel()
	for raw, test := range map[string]string{junitExample: "api::a", pytestExample: "tests/test_api.py::test_retry", jestExample: "a.test.js::suite retries", jestConsole: "tests/retry.test.js::retry responds in time", goStream: "p::T", actionGoPrelude + failedGoEvents: "repo/pkg::TestCase/fast", "##[group]Run pytest -v\npytest -v\n##[endgroup]\n" + pytestExample: "tests/test_api.py::test_retry"} {
		tests, err := NamedStepTests(t.Context(), []byte(raw), "failure")
		if err != nil || len(tests) == 0 || tests[0].Test != test || tests[0].Outcome != "fail" || len(tests[0].Signature) != 64 {
			t.Fatal(test, tests, err)
		}
		if raw == junitExample && (len(tests) != 2 || tests[1].Outcome != "pass") {
			t.Fatal(tests)
		}
		if _, err := NamedStepTests(t.Context(), []byte(raw), "success"); err == nil {
			t.Fatal(test, "wrong step accepted")
		}
	}
	pass := "tests/test_api.py::test_retry PASSED [100%]\n================ 1 passed in 0.10s ================"
	got, err := NamedStepTests(t.Context(), []byte(pass), "success")
	if err != nil || len(got) != 1 || got[0].Test != "tests/test_api.py::test_retry" || got[0].Outcome != "pass" {
		t.Fatal(got, err)
	}
}
func TestIncompleteStepReports(t *testing.T) {
	t.Parallel()
	for i, raw := range []string{
		strings.Replace(junitExample, `tests="2"`, `tests="3"`, 1), strings.Replace(junitExample, `name="b"`, `name="a"`, 1),
		strings.Replace(junitExample, "</failure>", "</failure><skipped/>", 1), "<!DOCTYPE testsuite>" + junitExample, junitExample + junitExample,
		strings.Replace(pytestExample, "1 failed", "2 failed", 1), strings.Replace(pytestExample, "late", "...", 1), pytestExample + "\nother", "npm ERR! failure\n" + pytestExample,
		strings.Replace(jestExample, "false", "true", 1), strings.Replace(jestExample, "late", "", 1), strings.Replace(jestConsole, "Ran all test suites.", "", 1), strings.ReplaceAll(jestConsole, "1 failed, 1 total", "2 failed, 2 total"), strings.Replace(jestConsole, "retry › responds in time", "Test suite failed to run", 1),
		strings.Replace(goStream, `{"Action":"fail","Package":"p"}`, "", 1),
		"##[group]Run pytest || exit 1\npytest || exit 1\n##[endgroup]\n" + pytestExample,
	} {
		if got, err := NamedStepTests(t.Context(), []byte(raw), "failure"); err == nil {
			t.Fatal(i, got)
		}
	}
}
func TestReportDepthAndCancellation(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&b, `<testsuite tests="%d"><testcase name="test_%d"/>`, 1000-i, i)
	}
	b.WriteString(strings.Repeat("</testsuite>", 1000))
	tests, err := NamedStepTests(t.Context(), []byte(b.String()), "success")
	if err != nil || len(tests) != 1000 {
		t.Fatal(len(tests), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NamedStepTests(ctx, []byte(b.String()), "success"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
