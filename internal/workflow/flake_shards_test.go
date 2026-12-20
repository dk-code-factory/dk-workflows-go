package workflow

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func flakeShardFixture(t *testing.T, incorrect bool) []byte {
	t.Helper()
	var raw bytes.Buffer
	z := zip.NewWriter(&raw)
	output := []byte(`{"Action":"start","Package":"fixture"}
{"Action":"run","Package":"fixture","Test":"TestIntermittent"}
{"Action":"output","Package":"fixture","Test":"TestIntermittent","Output":"    app_test.go:7: connection timed out\n"}
{"Action":"fail","Package":"fixture","Test":"TestIntermittent"}
{"Action":"fail","Package":"fixture"}
`)
	failed := value.Map{"argv": []string{"go", "test", "-json", "./..."}, "exit": 1, "timed_out": false,
		"log": "/tmp/ci-tests/command-002.jsonl", "sha256": value.Hash(output)}
	if incorrect {
		failed["exit"] = 2
	}
	manifest := value.Map{"schema": 1, "state": "failed", "complete": false, "error": goShardTestFailure,
		"shard": value.Map{"index": 2, "count": 12}, "commands": []any{
			value.Map{"exit": 0, "timed_out": false}, value.Map{"exit": 0, "timed_out": false}, failed,
		}}
	body, err := value.Canonical(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"ci-tests/manifest.json": body, "ci-tests/command-002.jsonl": output} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func TestFlakeShardEvidenceBindsExactArtifactAndFailure(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"exact", "wrong-run", "wrong-digest", "expired", "wrong-command-exit", "wrapper-failure"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			archive := flakeShardFixture(t, mode == "wrong-command-exit")
			job := github.FlakeJob{Head: strings.Repeat("a", 40), Job: "Go stable / ubuntu-latest / shard 2", Run: 11, Attempt: 3}
			step := github.FlakeStep{Number: 7, Conclusion: "failure", Log: []byte("python3 scripts/ci-go-tests.py --report-dir \"$RUNNER_TEMP/ci-tests\"\nCI Go validation failed: " + goShardTestFailure + "\n")}
			if mode == "wrapper-failure" {
				step.Log = []byte(strings.Replace(string(step.Log), goShardTestFailure, "coverage inventory changed", 1))
			}
			const name = "go-test-coverage-ubuntu-latest-stable-11-3-2"
			wr := value.Map{"head_sha": job.Head, "id": 11}
			a := value.Map{"id": 71, "name": name, "digest": "sha256:" + value.Hash(archive), "expired": false, "size_in_bytes": len(archive), "workflow_run": wr}
			switch mode {
			case "wrong-digest":
				a["digest"] = "sha256:" + strings.Repeat("a", 64)
			case "wrong-run":
				wr["id"] = 10
			case "expired":
				a["expired"] = true
			}
			api := repairEvidenceAPI{call: func(_ context.Context, method, endpoint string, _ value.Map) (any, error) {
				if method != "GET" || endpoint != "repos/o/r/actions/runs/11/artifacts?name="+name+"&per_page=10" {
					return nil, errors.New("unexpected artifact lookup")
				}
				return value.Map{"total_count": 1, "artifacts": []any{a}}, nil
			}, read: func(_ context.Context, endpoint string, limit int) ([]byte, bool, error) {
				if endpoint != "repos/o/r/actions/artifacts/71/zip" {
					return nil, false, errors.New("unexpected artifact read")
				}
				return archive, len(archive) > limit, nil
			}}
			c, err := newFlakeCollector(api, "github.com/o/r", 8)
			if err != nil {
				t.Fatal(err)
			}
			tests, digest, err := c.namedTests(context.Background(), job, step, "")
			if mode == "exact" {
				if err != nil || len(tests) != 1 || tests[0].Test != knownFlakeTest || digest == "" {
					t.Fatal(tests, digest, err)
				}
			} else if err == nil || digest != "" {
				t.Fatal(mode, tests, digest, err)
			}
		})
	}
}
