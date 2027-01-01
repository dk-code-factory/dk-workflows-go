package workflow

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var goShardJob = regexp.MustCompile(`^Go ([a-z0-9.-]+) / ([a-z0-9.-]+) / shard ([0-9]+)$`)
var goShardComplete = regexp.MustCompile(`^CI Go shard [0-9]+/[0-9]+ complete: [0-9]+ groups, [0-9]+ top-level tests/examples/fuzz targets$`)

type flakeShardCommand struct {
	Argv     []string `json:"argv"`
	Log      string   `json:"log"`
	Digest   string   `json:"sha256"`
	Exit     *int     `json:"exit"`
	TimedOut *bool    `json:"timed_out"`
	Observed []struct {
		Action, Package, Test string
	} `json:"observed_dispositions"`
}

type flakeShardManifest struct {
	Schema   int                 `json:"schema"`
	State    string              `json:"state"`
	Complete bool                `json:"complete"`
	Error    string              `json:"error"`
	Commands []flakeShardCommand `json:"commands"`
	Shard    struct {
		Index int `json:"index"`
		Count int `json:"count"`
	} `json:"shard"`
}

func (c *flakeCollector) namedTests(ctx context.Context, job github.FlakeJob, step github.FlakeStep, test string) ([]ci.NamedTest, string, error) {
	if err := ci.Phase(ctx, "named test report"); err != nil {
		return nil, "", err
	}
	named, err := ci.NamedStepTests(ctx, step.Log, step.Conclusion)
	if err == nil {
		return named, value.Hash(step.Log), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	match := goShardJob.FindStringSubmatch(job.Job)
	if len(match) == 0 || !goShardStep(step) {
		return nil, "", err
	}
	shard, _ := strconv.Atoi(match[3])
	name := fmt.Sprintf("go-test-coverage-%s-%s-%d-%d-%d", match[2], match[1], job.Run, job.Attempt, shard)
	archive, digest, err := github.FlakeArtifact(ctx, c.api, c.repo, job, name)
	if err != nil {
		return nil, "", err
	}
	named, err = flakeShardTests(ctx, archive, shard, step.Conclusion, test)
	if err != nil {
		return nil, "", err
	}
	return named, value.MustDigest([]string{value.Hash(step.Log), digest}), nil
}

const goShardTestFailure = "Go test command failed; coverage incomplete"

// Recognize the repository's explicit isolated command evidence. A failure
// from package discovery, wrapper setup, timeout, coverage reconciliation or
// any other pipeline command does not qualify.
func goShardStep(step github.FlakeStep) bool {
	var invocation, trustedEnd bool
	for _, line := range strings.Split(string(step.Log), "\n") {
		line = strings.TrimSpace(ci.ParseActionsLogLine(line))
		invocation = invocation || strings.HasPrefix(line, "python3 scripts/ci-go-tests.py --report-dir ") && strings.Contains(line, "/ci-tests")
		if step.Conclusion == "failure" {
			trustedEnd = trustedEnd || line == "CI Go validation failed: "+goShardTestFailure
		} else {
			trustedEnd = trustedEnd || goShardComplete.MatchString(line)
		}
	}
	return invocation && trustedEnd
}

func flakeShardTests(ctx context.Context, archive *zip.Reader, shard int, conclusion, test string) ([]ci.NamedTest, error) {
	invalid := errors.New("CI Go shard lacks complete attributable named-test evidence")
	data, err := flakeArchiveFile(archive, "ci-tests/manifest.json", 4<<20)
	if err != nil {
		return nil, err
	}
	var m flakeShardManifest
	if json.Unmarshal(data, &m) != nil || m.Schema != 1 || m.Shard.Index != shard || m.Shard.Count <= shard ||
		len(m.Commands) < 3 || len(m.Commands) > 100 ||
		conclusion == "failure" && (m.Complete || m.State != "failed" || m.Error != goShardTestFailure) ||
		conclusion == "success" && (!m.Complete || m.State != "passed" || m.Error != "") {
		return nil, invalid
	}
	var result []ci.NamedTest
	for i, cmd := range m.Commands {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wantExit := 0
		outcome := "success"
		if conclusion == "failure" && i == len(m.Commands)-1 {
			wantExit, outcome = 1, "failure"
		}
		if cmd.Exit == nil || *cmd.Exit != wantExit || cmd.TimedOut == nil || *cmd.TimedOut {
			return nil, invalid
		}
		// Package/test inventory commands are successful predecessors, not
		// providers of named test outcomes.
		if i < 2 || conclusion == "failure" && outcome != "failure" {
			continue
		}
		if outcome == "success" && test != "" && !slices.ContainsFunc(cmd.Observed, func(e struct{ Action, Package, Test string }) bool {
			return e.Action == "pass" && e.Package+"::"+e.Test == test
		}) {
			continue
		}
		if len(cmd.Argv) < 3 || cmd.Argv[0] != "go" || cmd.Argv[1] != "test" || !slices.Contains(cmd.Argv[2:], "-json") ||
			slices.ContainsFunc(cmd.Argv[2:], func(arg string) bool {
				return strings.HasPrefix(arg, "-exec") || strings.HasPrefix(arg, "-toolexec")
			}) {
			return nil, invalid
		}
		name := fmt.Sprintf("command-%03d.jsonl", i)
		if !strings.HasSuffix(cmd.Log, "/"+name) && !strings.HasSuffix(cmd.Log, "\\"+name) {
			return nil, invalid
		}
		log, err := flakeArchiveFile(archive, "ci-tests/"+name, 4<<20)
		if err != nil || value.Hash(log) != cmd.Digest {
			return nil, errors.Join(err, invalid)
		}
		tests, err := ci.FlakeGoArtifactTests(ctx, log, outcome)
		if err != nil {
			return nil, err
		}
		for _, row := range tests {
			if outcome == "failure" || test == "" || row.Test == test {
				result = append(result, row)
			}
		}
	}
	if len(result) == 0 || conclusion == "success" && test != "" && len(result) != 1 {
		return nil, invalid
	}
	return result, nil
}

func flakeArchiveFile(archive *zip.Reader, name string, limit int64) ([]byte, error) {
	var selected *zip.File
	for _, f := range archive.File {
		if f.Name != name {
			continue
		}
		if selected != nil {
			return nil, errors.New("ambiguous CI named-test artifact member")
		}
		selected = f
	}
	if selected == nil || selected.UncompressedSize64 > uint64(limit) {
		return nil, errors.New("CI named-test artifact member unavailable or exceeds bound")
	}
	stream, err := selected.Open()
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.Join(err, errors.New("CI named-test artifact member exceeds bound"))
	}
	return data, nil
}
