package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFlakeHistory(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"target", "unfiltered", "stale", "missing", "limit", "wrong repository"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			head := strings.Repeat("a", 40)
			loc := storage.Locations{Home: t.TempDir()}
			r := Runtime{Locations: loc, Directory: t.TempDir(), Repository: "github.com/o/r", Engine: &Engine{Config: config.Loader{Locations: loc}}}
			now := time.Now().UTC().Format(time.RFC3339)
			run, _ := flakeAttemptResponses(10, 2, 12, head, knownFlakeWorkflow, "test", "success", now)
			run["created_at"] = now
			if mode == "wrong repository" {
				run["repository"] = value.Map{"full_name": "o/other"}
			}
			rows := map[string]any{}
			logs := map[string][]byte{}
			for n := 1; n <= 2; n++ {
				conclusion, outcome := "failure", "fail"
				if n == 2 {
					conclusion, outcome = "success", "pass"
				}
				base := fmt.Sprintf("repos/o/r/actions/runs/10/attempts/%d", n)
				metadata, jobs := flakeAttemptResponses(10, n, 10+n, head, knownFlakeWorkflow, "test", conclusion, now)
				if mode == "stale" && n == 2 {
					metadata["head_sha"] = strings.Repeat("b", 40)
				}
				rows[base], rows[base+"/jobs?per_page=100"] = metadata, jobs
				logs[base+"/logs"] = makeFlakeArchive(t, "test", "TestIntermittent", knownFlakeOutput, outcome)
				if mode == "target" {
					logs[base+"/logs"] = makeFlakeArchive(t, "test", "TestIntermittent", knownFlakeOutput, outcome, "TestSibling")
				}
			}
			downloads := 0
			r.API = repairEvidenceAPI{call: func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					t.Fatal("unexpected write")
				}
				if raw, ok := rows[path]; ok {
					return raw, nil
				}
				prefix := "repos/o/r/actions/workflows/test.yml/runs?"
				if mode == "unfiltered" {
					prefix = "repos/o/r/actions/runs?"
				}
				if !strings.HasPrefix(path, prefix) || !strings.Contains(path, "created=%3E%3D") || !strings.Contains(path, "status=completed") || !strings.Contains(path, "per_page=2") {
					t.Fatal(path)
				}
				total := 1
				if mode == "limit" {
					total = 3
				}
				return value.Map{"total_count": total, "workflow_runs": []any{run}}, nil
			}, read: func(_ context.Context, path string, _ int) ([]byte, bool, error) {
				downloads++
				data, ok := logs[path]
				if !ok {
					t.Fatal(path)
				}
				return data, mode == "missing", nil
			}}
			filters := value.Map{"mode": "history", "workflow": knownFlakeWorkflow, "job": "test", "test": knownFlakeTest}
			if mode == "unfiltered" {
				filters = value.Map{"mode": "history"}
			}
			req := Request{ID: "history", Invocation: config.Invocation{Skill: ciFlakesSkill, Options: value.Map{"max_runs": 2}}, Inputs: value.Map{"flakes": filters}}
			out, err := r.flakeEvidence(t.Context(), req)
			if mode == "wrong repository" {
				if err == nil || downloads != 0 {
					t.Fatal("substituted repository", err)
				}
				return
			}
			if err != nil || !out.Complete || out.Report["authority"] != false || out.Report["limited"] != (mode == "limit") {
				t.Fatal(out, err)
			}
			saved, err := storage.Read(value.String(out.Report["evidence_file"]))
			if err != nil || value.MustDigest(saved) != out.Report["digest"] || !value.Equal(saved["attempts"], 2) {
				t.Fatal(saved, err)
			}
			observed := value.List(saved["observations"])
			missing := value.List(saved["missing"])
			switch mode {
			case "missing":
				if len(missing) != 2 || len(observed) != 0 {
					t.Fatal(saved)
				}
			case "stale":
				if downloads != 1 || len(missing) != 1 || len(observed) != 1 {
					t.Fatal(saved)
				}
			default:
				if downloads != 2 || len(missing) != 0 || len(observed) != 2 || value.Obj(observed[0])["outcome"] != "fail" || value.Obj(observed[1])["outcome"] != "pass" {
					t.Fatal(saved)
				}
			}
			again, err := r.flakeEvidence(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "missing" {
				if downloads != 4 || value.Int(again.Report["cached_attempts"]) != 0 {
					t.Fatal("cached missing evidence", again)
				}
			} else if mode == "stale" {
				if downloads != 1 || value.Int(again.Report["cached_attempts"]) != 1 {
					t.Fatal(again, downloads)
				}
			} else if downloads != 2 || value.Int(again.Report["cached_attempts"]) != 2 || !value.Equal(again.Report["observations"], observed) {
				t.Fatal("failed reuse", again, downloads)
			}
			if mode == "target" {
				registry, err := storage.Read(value.String(out.Report["registry_file"]))
				if err != nil || len(value.List(registry["observations"])) != 2 {
					t.Fatal("unexpected sibling evidence", registry, err)
				}
				for _, item := range value.List(registry["observations"]) {
					if value.Obj(item)["test"] != knownFlakeTest {
						t.Fatal(item)
					}
				}
				dir := filepath.Dir(value.String(out.Report["evidence_file"]))
				files, err := filepath.Glob(filepath.Join(dir, "attempts", "*.json"))
				if err != nil || len(files) != 2 {
					t.Fatal(files, err)
				}
				if err = os.WriteFile(files[0], []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
				repaired, err := r.flakeEvidence(t.Context(), req)
				if err != nil || downloads != 3 || value.Int(repaired.Report["cached_attempts"]) != 1 {
					t.Fatal(repaired, err, downloads)
				}
				metadata := value.Obj(rows["repos/o/r/actions/runs/10/attempts/1"])
				metadata["updated_at"] = "new revision"
				changed, err := r.flakeEvidence(t.Context(), req)
				if err != nil || downloads != 4 || value.Int(changed.Report["cached_attempts"]) != 1 {
					t.Fatal(changed, err, downloads)
				}
				filters["test"] = "fixture::TestSibling"
				sibling, err := r.flakeEvidence(t.Context(), req)
				if err != nil || downloads != 4 || value.Int(sibling.Report["cached_attempts"]) != 2 || value.Int(sibling.Report["observation_count"]) != 2 {
					t.Fatal(sibling, err, downloads)
				}
				for _, item := range value.List(sibling.Report["observations"]) {
					if value.Obj(item)["test"] != filters["test"] {
						t.Fatal(item)
					}
				}
				filters["test"] = "different"
				other, err := r.flakeEvidence(t.Context(), req)
				if err != nil || downloads != 4 || value.Int(other.Report["cached_attempts"]) != 2 || value.Int(other.Report["observation_count"]) != 0 {
					t.Fatal(other, err, downloads)
				}
			}

		})
	}
}
