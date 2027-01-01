package ci

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type NamedTest struct {
	Test      string `json:"test"`
	Outcome   string `json:"outcome"`
	Signature string `json:"signature,omitempty"`
}

var actionTimestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z `)
var actionColor = regexp.MustCompile("\x1b\\[[0-9;]*m")
var testSummary = regexp.MustCompile(`^\s*--- (?:FAIL|PASS|SKIP): \S+ \(\d+(?:\.\d+)?s\)\s*$`)
var jobFailureFooter = regexp.MustCompile(`^##\[error\]Process completed with exit code 1\.$`)

type goTestEvent struct {
	Action, Package, Test, Output string
}

type goTestOutcome struct {
	started bool
	state   string
	output  []string
}

// FlakeStepTests supports the complete JSON stream from a direct Go test
// invocation. A shell wrapper or a second command can fail independently of a
// named test and is ineligible. Log text is parsed as data only.
func FlakeStepTests(log []byte, step string) ([]NamedTest, error) {
	return parseFlakeGoTests(context.Background(), log, step, true, false)
}

// FlakeGoArtifactTests parses an isolated machine stream authenticated by a
// GitHub artifact and its run, attempt, job, command and stream manifest.
func FlakeGoArtifactTests(ctx context.Context, log []byte, step string) ([]NamedTest, error) {
	return parseFlakeGoTests(ctx, log, step, false, false)
}

func ParseActionsLogLine(line string) string {
	return actionColor.ReplaceAllString(actionTimestamp.ReplaceAllString(strings.TrimPrefix(line, "\ufeff"), ""), "")
}

func parseFlakeGoTests(ctx context.Context, log []byte, step string, actionLog, isolated bool) ([]NamedTest, error) {
	invalid := errors.New("step lacks complete isolated Go named-test evidence")
	if !utf8.Valid(log) || (step != "success" && step != "failure") {
		return nil, invalid
	}
	lines := bufio.NewScanner(bytes.NewReader(log))
	lines.Buffer(make([]byte, 4096), 128<<10)
	command := ""
	repeated, started, finished := false, !actionLog, false
	packages := map[string]*goTestOutcome{}
	tests := map[[2]string]*goTestOutcome{}
	extraOutput := map[string]bool{}
	for lines.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rawLine := lines.Text()
		if actionLog {
			rawLine = ParseActionsLogLine(rawLine)
		}
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !started {
			if command == "" {
				script, ok := strings.CutPrefix(line, "##[group]Run ")
				args := strings.Fields(script)
				if !ok || len(args) < 3 || args[0] != "go" || args[1] != "test" || !slices.Contains(args[2:], "-json") ||
					strings.ContainsAny(script, "`$;&|<>\\") || slices.ContainsFunc(args, func(arg string) bool {
					return strings.HasPrefix(arg, "-exec") || strings.HasPrefix(arg, "-toolexec")
				}) {
					return nil, invalid
				}
				command = script
				continue
			}
			if line == "##[endgroup]" && repeated {
				started = true
				continue
			}
			if !repeated {
				if line != command {
					return nil, invalid
				}
				repeated = true
				continue
			}
			if !strings.HasPrefix(line, "shell:") && !strings.HasPrefix(line, "env:") && !preludeEnvironment(rawLine) {
				return nil, invalid
			}
			continue
		}
		if actionLog && jobFailureFooter.MatchString(line) && step == "failure" && !finished {
			finished = true
			continue
		}
		var e goTestEvent
		if finished || json.Unmarshal([]byte(line), &e) != nil || e.Package == "" {
			return nil, invalid
		}
		if e.Test == "" {
			if !recordGoPackage(packages, extraOutput, e) {
				return nil, invalid
			}
			continue
		}
		key := [2]string{e.Package, e.Test}
		test := tests[key]
		if test == nil {
			test = &goTestOutcome{started: isolated && e.Action == "output"}
			tests[key] = test
		}
		if test.state != "" {
			return nil, invalid
		}
		switch e.Action {
		case "run":
			if test.started {
				return nil, invalid
			}
			test.started = true
		case "pause", "cont":
			if !test.started {
				return nil, invalid
			}
		case "output":
			raw := strings.TrimSuffix(e.Output, "\n")
			trim := strings.TrimSpace(raw)
			if !strings.HasPrefix(trim, "=== ") && !testSummary.MatchString(raw) {
				test.output = append(test.output, raw)
			}
		case "pass", "fail", "skip":
			if !test.started {
				return nil, invalid
			}
			test.state = e.Action
		default:
			return nil, invalid
		}
	}
	if lines.Err() != nil || len(packages) == 0 || len(tests) == 0 {
		return nil, invalid
	}
	var named []NamedTest
	failedPackages := map[string]bool{}
	failedParents := map[[2]string]bool{}
	for key, test := range tests {
		if test.state == "fail" {
			parent, _, ok := strings.Cut(key[1], "/")
			for ok {
				failedParents[[2]string{key[0], parent}] = true
				next := len(parent) + 1
				idx := strings.IndexByte(key[1][next:], '/')
				ok = idx >= 0
				if ok {
					parent = key[1][:next+idx]
				}
			}
		}
	}
	for key, test := range tests {
		pkg := packages[key[0]]
		if pkg == nil || test.state == "" {
			return nil, invalid
		}
		item := NamedTest{Test: key[0] + "::" + key[1], Outcome: test.state}
		if test.state == "fail" {
			if pkg.state != "fail" {
				return nil, invalid
			}
			if len(test.output) == 0 && failedParents[key] {
				continue
			}
			if len(test.output) == 0 {
				return nil, invalid
			}
			item.Signature = value.MustDigest(test.output)
			failedPackages[key[0]] = true
		}
		named = append(named, item)
	}
	allSuccessful := true
	for name, pkg := range packages {
		if pkg.state == "" || extraOutput[name] && pkg.state == "fail" || (pkg.state == "fail") != failedPackages[name] {
			return nil, invalid
		}
		allSuccessful = allSuccessful && pkg.state != "fail"
	}
	if allSuccessful != (step == "success") {
		return nil, invalid
	}
	slices.SortFunc(named, func(a, b NamedTest) int { return strings.Compare(a.Test, b.Test) })
	return named, nil
}

func recordGoPackage(packages map[string]*goTestOutcome, output map[string]bool, e goTestEvent) bool {
	pkg := packages[e.Package]
	if pkg == nil {
		pkg = &goTestOutcome{}
		packages[e.Package] = pkg
	}
	if pkg.state != "" {
		return false
	}
	switch e.Action {
	case "start":
		if pkg.started {
			return false
		}
		pkg.started = true
	case "pass", "fail", "skip":
		pkg.state = e.Action
	case "output":
		trim := strings.TrimSpace(e.Output)
		if trim != "" && trim != "PASS" && trim != "FAIL" && !strings.HasPrefix(trim, "FAIL\t") &&
			!strings.HasPrefix(trim, "ok\t") && !strings.HasPrefix(trim, "?\t") {
			output[e.Package] = true
		}
	default:
		return false
	}
	return true
}

func preludeEnvironment(raw string) bool {
	key, _, ok := strings.Cut(strings.TrimSpace(raw), ": ")
	return ok && (strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "\t")) && key != "" && strings.Trim(key, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ_") == ""
}
