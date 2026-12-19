package workflow

import (
	"context"
	"encoding/json"
	"fmt"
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

// Exercise the provider adapter contract with an in-memory backend. Tests never
// install a runtime, authenticate or spend provider quota.
func TestRestrictedLeafComponent(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".universal-runtime"), []byte("universal-ai-sdk-native-v2\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			checkout := t.TempDir()
			sentinel := "go-leaf-component-" + string(provider)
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
			w := SDKWorker{Config: loader, Provider: provider, Backend: leafBackend(func(ctx context.Context, request agents.Request) (agents.Response, error) {
				if request.Agent.Provider != provider {
					return agents.Response{}, fmt.Errorf("provider changed: %s", request.Agent.Provider)
				}
				decision, err := request.Agent.OnApproval(ctx, agents.ApprovalRequest{})
				if err != nil || decision != agents.Deny {
					return agents.Response{}, fmt.Errorf("native approval was enabled: %v %v", decision, err)
				}
				summary := ""
				for _, tool := range request.Agent.Tools {
					switch tool.Name {
					case "read_assignment":
						if _, err := tool.Execute(ctx, json.RawMessage(`{}`)); err != nil {
							return agents.Response{}, err
						}
					case "read_file":
						result, err := tool.Execute(ctx, json.RawMessage(`{"path":"sentinel.txt"}`))
						if err != nil {
							return agents.Response{}, err
						}
						lines, ok := value.Obj(result)["lines"].([]string)
						if !ok {
							return agents.Response{}, fmt.Errorf("read_file returned invalid lines: %v", result)
						}
						summary = strings.Join(lines, "\n")
					case "exec_command", "Bash", "write_file":
						return agents.Response{}, fmt.Errorf("read-only leaf exposed an executable or editing tool: %s", tool.Name)
					}
				}
				raw, err := value.Canonical(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"sentinel.txt"}, "summary": summary})
				return agents.Response{Text: string(raw)}, err
			}), Directory: checkout, Tools: func(Request) ([]agents.Tool, error) { return tools, nil }, AssignmentSetup: func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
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
			out, err := w.Execute(ctx, Request{ID: "restricted-component", Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Behavior: value.Map{"default": value.Map{"override": "Call the Go read_file tool for sentinel.txt. Return the exact contents in the summary field of your JSON report. Do not use other tools."}}, Options: value.Map{}, Required: true}})
			if err != nil {
				t.Fatal(err)
			}
			if !out.Complete || out.Report["summary"] != sentinel || calls.Load() == 0 || receipts.Load() != 1 || assignments.Load() == 0 {
				t.Fatalf("restricted leaf failed: complete=%v calls=%d receipts=%d assignment_reads=%d report=%s", out.Complete, calls.Load(), receipts.Load(), assignments.Load(), out.Original)
			}
		})
	}
}
