package ci

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var incomplete = errors.New("incomplete or ambiguous named test report")
var nonTestError = regexp.MustCompile(`(?im)^(?:npm (?:ERR!|error)|error:|fatal:|##\[error\])`)
var runner = regexp.MustCompile(`^(?:(?:python3? -m |uv run )?pytest|(?:npx )?jest|(?:npx )?vitest|dotnet test|ctest)(?: [a-zA-Z0-9./_=,:@+-]+)*$`)

// NamedStepTests accepts an isolated reporter stream or one direct runner
// command. A wrapper, aggregate pass or failed setup never provides proof.
func NamedStepTests(ctx context.Context, log []byte, step string) ([]NamedTest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(log) > 128<<10 || !utf8.Valid(log) || step != "success" && step != "failure" {
		return nil, incomplete
	}
	if goTests, err := parseFlakeGoTests(ctx, log, step, true, false); err == nil {
		return goTests, ctx.Err()
	}
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(ParseActionsLogLine(line), "\r")
	}
	wrapped := false
	if command, ok := strings.CutPrefix(lines[0], "##[group]Run "); ok {
		wrapped = true
		if !runner.MatchString(command) || len(lines) < 4 || strings.TrimSpace(lines[1]) != command {
			return nil, incomplete
		}
		i := 2
		for ; i < len(lines) && lines[i] != "##[endgroup]"; i++ {
			if !strings.HasPrefix(lines[i], "shell:") && !strings.HasPrefix(lines[i], "env:") && !preludeEnvironment(lines[i]) {
				return nil, incomplete
			}
		}
		if i >= len(lines)-1 {
			return nil, incomplete
		}
		lines = lines[i+1:]
	}
	footer := "##[error]Process completed with exit code "
	if last := lines[len(lines)-1]; strings.HasPrefix(last, footer) {
		if !(step == "failure" && last == footer+"1." || step == "success" && last == footer+"0.") {
			return nil, incomplete
		}
		lines = lines[:len(lines)-1]
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	var tests []NamedTest
	var err error
	switch {
	case strings.HasPrefix(text, "<"):
		tests, err = junitReport(ctx, text)
	case strings.HasPrefix(text, "{"):
		if !wrapped {
			var event goTestEvent
			if json.Unmarshal([]byte(lines[0]), &event) == nil && event.Package != "" && event.Action != "" {
				return parseFlakeGoTests(ctx, []byte(text), step, false, true)
			}
		}
		tests, err = jestJSON(ctx, text)
	case nonTestError.MatchString(text):
		return nil, incomplete
	case strings.Contains(text, "Test Suites:"):
		tests, err = jestText(ctx, text)
	default:
		tests, err = pytestReport(ctx, text)
	}
	if err != nil {
		return nil, err
	}
	if len(tests) == 0 {
		return nil, incomplete
	}
	failed := false
	seen := map[string]bool{}
	for i, t := range tests {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !value.Text(t.Test) || seen[t.Test] {
			return nil, incomplete
		}
		seen[t.Test] = true
		if t.Outcome == "fail" {
			if !value.Text(t.Signature) {
				return nil, incomplete
			}
			tests[i].Signature = value.MustDigest(strings.Split(strings.TrimSpace(t.Signature), "\n"))
			failed = true
		}
	}
	if failed != (step == "failure") {
		return nil, incomplete
	}
	return tests, nil
}

type suite struct {
	name   string
	attrs  map[string]string
	totals [4]int
}

func junitReport(ctx context.Context, text string) ([]NamedTest, error) {
	d := xml.NewDecoder(strings.NewReader(text))
	var stack []suite
	var tests []NamedTest
	var current *NamedTest
	var message strings.Builder
	var collecting, done bool
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tok, err := d.Token()
		if err == io.EOF && done {
			return tests, nil
		}
		if err != nil {
			return nil, incomplete
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, incomplete
		case xml.CharData:
			if collecting {
				message.Write(t)
			} else if len(stack) == 0 && strings.TrimSpace(string(t)) != "" {
				return nil, incomplete
			}
		case xml.StartElement:
			n := t.Name.Local
			if done || t.Name.Space != "" || len(stack) > 1024 || len(stack) == 0 && n != "testsuite" && n != "testsuites" {
				return nil, incomplete
			}
			attrs := map[string]string{}
			for _, a := range t.Attr {
				if _, ok := attrs[a.Name.Local]; ok {
					return nil, incomplete
				}
				attrs[a.Name.Local] = a.Value
			}
			stack = append(stack, suite{name: n, attrs: attrs})
			switch n {
			case "testcase":
				if current != nil || !value.Text(attrs["name"]) {
					return nil, incomplete
				}
				name := attrs["name"]
				prefix := attrs["classname"]
				if prefix == "" {
					prefix = attrs["file"]
				}
				if prefix != "" {
					name = prefix + "::" + name
				}
				current = &NamedTest{Test: name, Outcome: "pass"}
				stack[len(stack)-1].totals[0]++
			case "failure", "error", "skipped":
				if current == nil || stack[len(stack)-2].name != "testcase" || current.Outcome != "pass" {
					return nil, incomplete
				}
				k := map[string]int{"failure": 1, "error": 2, "skipped": 3}[n]
				stack[len(stack)-1].totals[k]++
				if n == "skipped" {
					current.Outcome = "skip"
				} else {
					current.Outcome = "fail"
					collecting = true
					message.Reset()
					message.WriteString(attrs["message"] + "\n")
				}
			}
		case xml.EndElement:
			s := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch s.name {
			case "failure", "error":
				collecting = false
				current.Signature = message.String()
			case "testcase":
				tests = append(tests, *current)
				current = nil
			case "testsuite", "testsuites":
				for i, k := range []string{"tests", "failures", "errors", "skipped"} {
					raw, ok := s.attrs[k]
					if !ok && !(s.name == "testsuite" && k == "tests") {
						continue
					}
					n, e := strconv.Atoi(raw)
					if e != nil || n != s.totals[i] {
						return nil, incomplete
					}
				}
			}
			if len(stack) == 0 {
				done = true
			} else {
				for i, n := range s.totals {
					stack[len(stack)-1].totals[i] += n
				}
			}
		}
	}
}

var pytestFooter = regexp.MustCompile(`(?m)^=+ (.+?) in [0-9]+(?:\.[0-9]+)?s(?: \([^\n]*\))? =+$`)
var pytestFailure = regexp.MustCompile(`^FAILED (\S+) - (.+)$`)
var pytestPass = regexp.MustCompile(`^(\S+::\S+) PASSED(?:\s+\[.*\])?\s*$`)
var summaryCount = regexp.MustCompile(`^(\d+) ([a-z]+)$`)

func summaryCounts(s string, kinds []string) (map[string]int, error) {
	result := map[string]int{}
	for _, part := range strings.Split(s, ",") {
		match := summaryCount.FindStringSubmatch(strings.TrimSpace(part))
		if match == nil || !slices.Contains(kinds, match[2]) {
			return nil, incomplete
		}
		n, err := strconv.Atoi(match[1])
		_, duplicate := result[match[2]]
		if err != nil || duplicate || n > 10000000 {
			return nil, incomplete
		}
		result[match[2]] = n
	}
	return result, nil
}
func pytestReport(ctx context.Context, text string) ([]NamedTest, error) {
	matches := pytestFooter.FindAllStringSubmatch(text, -1)
	if len(matches) != 1 || !strings.HasSuffix(text, matches[0][0]) {
		return nil, incomplete
	}
	counts, err := summaryCounts(matches[0][1], []string{"failed", "passed", "skipped", "xfailed", "xpassed", "deselected", "warnings", "warning"})
	if err != nil {
		return nil, err
	}
	var tests []NamedTest
	for line := range strings.SplitSeq(text, "\n") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if m := pytestFailure.FindStringSubmatch(line); m != nil {
			if strings.Contains(m[2], "...") || strings.Contains(m[2], "…") {
				return nil, incomplete
			}
			tests = append(tests, NamedTest{m[1], "fail", m[2]})
			counts["failed"]--
		} else if m := pytestPass.FindStringSubmatch(line); m != nil {
			tests = append(tests, NamedTest{Test: m[1], Outcome: "pass"})
			counts["passed"]--
		} else if strings.HasPrefix(line, "FAILED ") || strings.HasPrefix(line, "ERROR ") {
			return nil, incomplete
		}
	}
	if counts["failed"] != 0 || counts["passed"] < 0 {
		return nil, incomplete
	}
	return tests, nil
}

func jestJSON(ctx context.Context, text string) ([]NamedTest, error) {
	var report struct {
		NumTotalTestSuites, NumTotalTests, NumFailedTests, NumPassedTests *int
		NumRuntimeErrorTestSuites                                         int
		WasInterrupted                                                    *bool
		TestResults                                                       []struct {
			Name             string
			TestExecError    any
			AssertionResults []struct {
				FullName, Status string
				FailureMessages  []string
			}
		}
	}
	if jsonunicode.Validate([]byte(text)) != nil || json.Unmarshal([]byte(text), &report) != nil || report.NumTotalTestSuites == nil || *report.NumTotalTestSuites != len(report.TestResults) || report.WasInterrupted == nil || *report.WasInterrupted || report.NumRuntimeErrorTestSuites != 0 {
		return nil, incomplete
	}
	var tests []NamedTest
	counts := map[string]int{}
	for _, s := range report.TestResults {
		if !value.Text(s.Name) || s.TestExecError != nil || len(s.AssertionResults) == 0 {
			return nil, incomplete
		}
		for _, a := range s.AssertionResults {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			outcome := map[string]string{"passed": "pass", "failed": "fail", "pending": "skip", "todo": "skip"}[a.Status]
			if outcome == "" || !value.Text(a.FullName) {
				return nil, incomplete
			}
			counts[outcome]++
			message := actionColor.ReplaceAllString(strings.Join(a.FailureMessages, "\n"), "")
			if outcome != "fail" && value.Text(message) {
				return nil, incomplete
			}
			tests = append(tests, NamedTest{s.Name + "::" + a.FullName, outcome, message})
		}
	}
	if report.NumTotalTests == nil || *report.NumTotalTests != len(tests) || report.NumFailedTests == nil || *report.NumFailedTests != counts["fail"] || report.NumPassedTests == nil || *report.NumPassedTests != counts["pass"] {
		return nil, incomplete
	}
	return tests, nil
}

var jestSection = regexp.MustCompile(`^(FAIL|PASS)\s+(\S+)(?:\s+\([^\n]*\))?\s*$`)
var jestEnd = regexp.MustCompile(`^Ran all test suites(?: matching .+)?\.$`)

func jestText(ctx context.Context, text string) ([]NamedTest, error) {
	lines := strings.Split(text, "\n")
	if !jestEnd.MatchString(lines[len(lines)-1]) {
		return nil, incomplete
	}
	var tests []NamedTest
	var file, name string
	var detail []string
	failed, sections, failedSections, start := false, 0, 0, 0
	var suites, totals map[string]int
	finish := func() {
		if name != "" {
			tests = append(tests, NamedTest{file + "::" + name, "fail", strings.Join(detail, "\n")})
			name = ""
			detail = nil
		}
	}
	for _, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		section := jestSection.FindStringSubmatch(line)
		if section != nil || strings.HasPrefix(line, "Test Suites:") || strings.HasPrefix(line, "Tests:") {
			finish()
			if failed && len(tests) == start {
				return nil, incomplete
			}
			if section != nil {
				if suites != nil {
					return nil, incomplete
				}
				failed, file, start = section[1] == "FAIL", section[2], len(tests)
				sections++
				if failed {
					failedSections++
				}
				continue
			}
			prefix := "Test Suites:"
			if strings.HasPrefix(line, "Tests:") {
				prefix = "Tests:"
			}
			counts, e := summaryCounts(strings.TrimPrefix(line, prefix), []string{"failed", "passed", "skipped", "todo", "total"})
			if e != nil || counts["total"] < 1 || counts["total"] != counts["failed"]+counts["passed"]+counts["skipped"]+counts["todo"] {
				return nil, incomplete
			}
			if prefix == "Tests:" {
				if suites == nil || totals != nil {
					return nil, incomplete
				}
				totals = counts
			} else {
				if suites != nil {
					return nil, incomplete
				}
				suites = counts
			}
		} else if title, ok := strings.CutPrefix(strings.TrimSpace(line), "● "); ok {
			if suites != nil || !failed || title == "Test suite failed to run" {
				return nil, incomplete
			}
			finish()
			name = strings.ReplaceAll(title, " › ", " ")
		} else if name != "" {
			detail = append(detail, line)
		}
	}
	if totals == nil || sections != suites["total"] || failedSections != suites["failed"] || len(tests) != totals["failed"] {
		return nil, incomplete
	}
	return tests, nil
}
