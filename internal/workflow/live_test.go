package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Live checks are separate from unit tests and never load or copy credentials.
// The caller explicitly prepares a private native runtime and opts into quota use.
func TestLiveRestrictedLeaves(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			if os.Getenv("DK_WORKFLOWS_LIVE_"+strings.ToUpper(string(provider))) != "1" {
				t.Skip("explicit live provider opt-in required")
			}
			dir := os.Getenv("DK_WORKFLOWS_LIVE_RUNTIME")
			if dir == "" {
				t.Fatal("DK_WORKFLOWS_LIVE_RUNTIME required")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			checkout := t.TempDir()
			sentinel := "go-leaf-live-" + string(provider)
			if err := os.WriteFile(filepath.Join(checkout, "sentinel.txt"), []byte(sentinel), 0600); err != nil {
				t.Fatal(err)
			}
			tools, err := RepositoryTools(checkout, false)
			if err != nil {
				t.Fatal(err)
			}
			var calls, receipts, assignments atomic.Int32
			for n := range tools {
				if tools[n].Name == "read_file" {
					original := tools[n].Execute
					tools[n].Execute = func(ctx context.Context, b json.RawMessage) (any, error) { calls.Add(1); return original(ctx, b) }
				}
			}
			loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
			w := SDKWorker{Config: loader, Provider: provider, Backend: &agents.SDKRuntime{Directory: dir}, Directory: checkout, Tools: func(Request) ([]agents.Tool, error) { return tools, nil }, AssignmentSetup: func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
				return InstallAssignment(ctx, dir, p, r, loader, "", "")
			}, AssignmentReader: func(name string) (agents.Tool, error) {
				tool, err := AssignmentReader(dir, name)
				if err != nil {
					return tool, err
				}
				read := tool.Execute
				tool.Execute = func(ctx context.Context, b json.RawMessage) (any, error) { assignments.Add(1); return read(ctx, b) }
				return tool, nil
			}, OnResult: func(_ Request, r agents.Result) error {
				if r.TaskID != "" {
					receipts.Add(1)
				}
				return nil
			}}
			out, err := w.Execute(ctx, Request{ID: "restricted-live", Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Behavior: value.Map{"default": value.Map{"override": "Call the Go read_file tool for sentinel.txt. Return the exact contents in the summary field of your JSON report. Do not use other tools."}}, Options: value.Map{}, Required: true}})
			if err != nil {
				t.Fatal(err)
			}
			if !out.Complete || out.Report["summary"] != sentinel || calls.Load() == 0 || receipts.Load() != 1 || assignments.Load() == 0 {
				t.Fatalf("restricted leaf failed: complete=%v calls=%d receipts=%d assignment_reads=%d report=%s", out.Complete, calls.Load(), receipts.Load(), assignments.Load(), out.Original)
			}
		})
	}
}
