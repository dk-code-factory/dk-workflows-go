package experiment

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// TestSelectiveTraceReplay is an opt-in deterministic transport comparison.
// It replays actual saved search requests against the exact pinned source head,
// and checks that no legacy match/context was lost. It makes no provider calls
// and does not estimate tokens from byte counts.
func TestSelectiveTraceReplay(t *testing.T) {
	t.Parallel()
	root := os.Getenv("SOURCE_TRACE_ROOT")
	if root == "" {
		t.Skip("set SOURCE_TRACE_ROOT to immutable experiment artifacts")
	}
	paths, e := filepath.Glob(filepath.Join(root, "runs", "*-go-paged", "tools.json"))
	if e != nil || len(paths) == 0 {
		t.Fatal("no paged Go traces", e)
	}
	rows := []value.Map{}
	for _, path := range paths {
		cell := filepath.Base(filepath.Dir(path))
		pr := strings.Split(cell, "-")[0]
		snapshot, e := storage.Read(filepath.Join(root, "snapshots", pr+".json"))
		if e != nil {
			t.Fatal(e)
		}
		data, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		var calls []value.Map
		if e = json.Unmarshal(data, &calls); e != nil {
			t.Fatal(e)
		}
		checkout := t.TempDir()
		loaded := map[string]bool{}
		stageCalls := map[string]int{}
		baselineBytes, candidateBytes, count := 0, 0, 0
		for _, call := range calls {
			stage := value.String(call["stage"])
			stageCalls[stage]++
			// Logs record calls before budget enforcement. Only first40 ran.
			// Review and verification run before any local progress edits.
			if stageCalls[stage] > 40 || (stage != "experiment/0" && stage != "experiment/1") || call["name"] != "search_file" {
				continue
			}
			args := value.Obj(call["input"])
			name := value.String(args["path"])
			if name == "" {
				continue
			}
			if !loaded[name] {
				content, e := git(context.Background(), root, "--git-dir="+filepath.Join(root, "source.git"), "show", value.String(snapshot["head"])+":"+name)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.MkdirAll(filepath.Dir(filepath.Join(checkout, name)), 0700); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(checkout, name), []byte(content), 0600); e != nil {
					t.Fatal(e)
				}
				loaded[name] = true
			}
			raw, _ := json.Marshal(args)
			before, e := searchTool(checkout).Execute(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			after, e := selectiveSearchTool(checkout).Execute(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			// Every match and all exact lines in its legacy context must exist
			// in one candidate region at exactly the same line numbers.
			old := value.Obj(before)
			current := value.Obj(after)
			if old["total_matches"] != current["total_matches"] {
				t.Fatal("match count changed", cell, name)
			}
			returned := searchContext(t, current)
			for n, match := range value.List(old["matches"]) {
				m := value.Obj(match)
				if value.Int(value.Obj(value.List(current["matches"])[n])["line"]) != value.Int(m["line"]) {
					t.Fatal("match changed", cell, name)
				}
				start := value.Int(m["context_start"])
				for j, line := range m["lines"].([]string) {
					if text, ok := returned[start+j]; !ok || text != line {
						t.Fatal("lost source context", cell, name, start+j)
					}
				}
			}
			b, _ := json.Marshal(before)
			c, _ := json.Marshal(after)
			baselineBytes += len(b)
			candidateBytes += len(c)
			count++
		}
		rows = append(rows, value.Map{"cell": cell, "search_calls": count, "baseline_json_bytes": baselineBytes, "candidate_json_bytes": candidateBytes, "saved_json_bytes": baselineBytes - candidateBytes, "method": "same recorded requests, same pinned head, exact selected match/context preservation; not token usage"})
	}
	out, _ := json.MarshalIndent(rows, "", "  ")
	t.Log(string(out))
	if path := os.Getenv("SOURCE_TRACE_REPORT"); path != "" {
		if e := storage.Write(path, rows); e != nil {
			t.Fatal(e)
		}
	}
}
