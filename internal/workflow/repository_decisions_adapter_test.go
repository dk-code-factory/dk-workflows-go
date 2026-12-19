package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func decisionAdapterCheckout(t *testing.T, ctx context.Context, repository string) (storage.Locations, string, *decisions.Store) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/fork/repo.git"}, {"remote", "add", "upstream", "https://github.com/main/repo.git"}} {
		if _, err := tasks.Git(ctx, root, args...); err != nil {
			t.Fatal(err)
		}
	}
	setupWrite(t, root, "pkg/input.go", "source")
	setupWrite(t, root, "AGENTS.md", "AMBIENT_ADAPTER_GUIDANCE_MUST_NOT_LOAD")
	store, err := decisions.New(loc, repository, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Keep callback ordering")); err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "callback", Revision: 1, Constraint: "Keep callback ordering", Rationale: "Consumers observe completion", UnsafeSimplification: "Swap callbacks", Consequence: "Observers see released state", Scope: decisions.Scope{Statement: "Callback completion", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: "pkg/input.go"}}}}}, Status: "provisional", Sources: []string{"proof"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
	if _, err := store.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	return loc, root, store
}

// This is the standalone production MCP adapter: the shared base has an explicit
// model/backend but its repository/upstream may be absent. Serve dispatches via
// Manager.ReadDecisions into the actual ReadDecisionTool, not a test matcher.
func decisionAdapterMCP(t *testing.T, ctx context.Context, loc storage.Locations, base *SDKWorker) func(value.Map) value.Map {
	t.Helper()
	release, err := base.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	slots := base.slots
	repository, upstream, provider, model, concurrency := base.Repository, base.Upstream, base.Provider, base.Model, base.Concurrency
	backend := reflect.ValueOf(base.Backend).Pointer()
	manager, err := plugin.New(ctx, loc, func(context.Context, string, plugin.Input) (value.Map, error) {
		return nil, errors.New("decision read started a workflow")
	})
	if err != nil {
		t.Fatal(err)
	}
	manager.ReadDecisions = func(ctx context.Context, name string, raw json.RawMessage) (value.Map, error) {
		return ReadDecisionTool(ctx, loc, base, name, raw)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { err := plugin.Serve(ctx, inR, outW, manager); _ = outW.Close(); done <- err }()
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("decision MCP adapter did not stop")
		}
		_ = outR.Close()
	})
	encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
	sequence := 0
	call := func(method string, params any) value.Map {
		t.Helper()
		sequence++
		if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": sequence, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var reply value.Map
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply["error"] != nil {
			t.Fatal(reply)
		}
		if base.Repository != repository || base.Upstream != upstream || base.Provider != provider || base.Model != model || base.Concurrency != concurrency || base.slots != slots || reflect.ValueOf(base.Backend).Pointer() != backend {
			t.Fatal("read adapter mutated shared SDK scope/backend/capacity")
		}
		return value.Obj(reply["result"])
	}
	call("initialize", value.Map{"protocolVersion": "2025-06-18"})
	if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	return func(query value.Map) value.Map {
		t.Helper()
		return call("tools/call", value.Map{"name": "search_decisions", "arguments": query})
	}
}

func TestMCPDecisionAdapterResolvesRepositoryAndUpstreamPrerequisites(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, scope, skill string
		supplied           bool
		blocked            bool
		pr                 string
	}{
		{"repository-blocker", "github.com/fork/repo", config.RepoDecisions, false, true, ""},
		{"upstream-blocker", "github.com/main/repo", config.RepoDecisions, false, true, ""},
		{"unaffected-skill", "github.com/fork/repo", "example:unrelated", false, false, ""},
		{"supplied-authoritative-scopes", "github.com/main/repo", config.RepoDecisions, true, false, ""},
		{"pr-selected-repository", "github.com/main/repo", config.RepoDecisions, false, true, "https://github.com/main/repo/pull/5"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			repository, upstream := "github.com/fork/repo", "github.com/main/repo"
			if test.supplied {
				repository, upstream = "github.com/assigned/repo", "github.com/assigned/upstream"
			}
			if test.pr != "" {
				repository = "github.com/main/repo"
			}
			loc, root, catalog := decisionAdapterCheckout(t, ctx, repository)
			loader := config.Loader{Locations: loc}
			path, err := loader.ScopePath(test.scope)
			if err != nil {
				t.Fatal(err)
			}
			settings := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "scoped-required-adapter", "kind": "capability", "required": true, "skills": []any{test.skill}}}}}}
			if err := storage.Write(path, settings); err != nil {
				t.Fatal(err)
			}
			if _, err := loader.Effective(config.RepoDecisions, repository, upstream, nil); err != nil {
				t.Fatal("stimulus must be valid scoped configuration", err)
			}
			original, err := catalog.Read("")
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			base := &SDKWorker{Config: loader, Provider: agents.Codex, Model: "fixture-model", Concurrency: 2, Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
				calls.Add(1)
				if len(r.Agent.Tools) != 0 || r.Agent.Directory == root || !strings.HasPrefix(r.Agent.Directory, catalog.Root+string(filepath.Separator)) {
					return agents.Response{}, errors.New("semantic adapter lost native isolation")
				}
				if strings.Contains(r.Prompt, "AMBIENT_ADAPTER_GUIDANCE_MUST_NOT_LOAD") {
					return agents.Response{}, errors.New("semantic adapter adopted ambient instructions")
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"matched_ids":["callback"]}`}, nil
			})}
			if test.supplied {
				base.Repository, base.Upstream = repository, upstream
			}
			read := decisionAdapterMCP(t, ctx, loc, base)
			query := value.Map{"directory": filepath.Join(root, "pkg"), "query": "callback completion", "paths": []any{"pkg/input.go"}}
			if test.pr != "" {
				query["pr"] = test.pr
			}
			result := read(query)
			taskStore, err := tasks.NewRepository(loc, repository, root)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := taskStore.Read()
			if err != nil {
				t.Fatal(err)
			}
			if test.blocked {
				if result["isError"] != true || result["structuredContent"] != nil || calls.Load() != 0 || len(value.Obj(manifest["entries"])) != 0 {
					t.Fatal("MCP omitted valid scoped capability blocker or invented native evidence", result, manifest, calls.Load())
				}
			} else {
				if result["isError"] == true || value.Obj(result["structuredContent"])["semantic_complete"] != true || calls.Load() != 1 {
					t.Fatal("unaffected/supplied-scope semantic adapter failed", result, calls.Load())
				}
				if again := read(query); again["isError"] == true || calls.Load() != 1 {
					t.Fatal("unchanged adapter repeated semantic work", again, calls.Load())
				}
			}
			after, err := catalog.Read("")
			if err != nil || decisions.Snapshot(after) != decisions.Snapshot(original) {
				t.Fatal("read adapter changed catalog/authority history", after, err)
			}
		})
	}
}

func TestMCPDecisionAdapterScopedPrerequisiteFreshness(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprint("during-execution=", during), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			const repository = "github.com/fork/repo"
			loc, root, catalog := decisionAdapterCheckout(t, ctx, repository)
			loader := config.Loader{Locations: loc}
			for _, item := range []struct{ scope, name string }{{repository, "repo-tool.conf"}, {"github.com/main/repo", "upstream-tool.conf"}} {
				setupWrite(t, root, item.name, "PRIVATE_PREREQUISITE_CONTENT_"+item.name)
				path, err := loader.ScopePath(item.scope)
				if err != nil {
					t.Fatal(err)
				}
				if err := storage.Write(path, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "environment": []any{value.Map{"name": item.name, "kind": "file", "required": true, "skills": []any{config.RepoDecisions}}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			// Requirements from both scopes must survive merging; use distinct top-level
			// requirement arrays so normal repository-over-upstream precedence is retained.
			upstreamPath, _ := loader.ScopePath("github.com/main/repo")
			if err := storage.Write(upstreamPath, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "upstream-tool.conf", "kind": "file", "required": true, "skills": []any{config.RepoDecisions}}}}}}); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			base := &SDKWorker{Config: loader, Provider: agents.Codex, Model: "fixture-model", Concurrency: 2, Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
				calls.Add(1)
				if len(r.Agent.Tools) != 0 || r.Agent.Directory == root || !strings.HasPrefix(r.Agent.Directory, catalog.Root+string(filepath.Separator)) {
					return agents.Response{}, errors.New("semantic prerequisite adapter lost isolation")
				}
				payload, err := value.Object([]byte(r.Prompt))
				if err != nil {
					return agents.Response{}, err
				}
				encoded, _ := value.Canonical(payload)
				if strings.Contains(string(encoded), "PRIVATE_PREREQUISITE_CONTENT_") || strings.Contains(string(encoded), "AMBIENT_ADAPTER_GUIDANCE_MUST_NOT_LOAD") {
					return agents.Response{}, errors.New("private source bytes leaked to semantic adapter")
				}
				rows := value.List(value.Obj(payload["repository_setup"])["requirements"])
				if len(rows) != 2 {
					return agents.Response{}, fmt.Errorf("adapter lost repository/upstream prerequisite scope: %v", rows)
				}
				for _, row := range rows {
					requirement := value.Obj(row)
					data, err := os.ReadFile(filepath.Join(root, value.String(requirement["name"])))
					if err != nil || requirement["fingerprint"] != value.Hash(data) {
						return agents.Response{}, fmt.Errorf("adapter consumed stale prerequisite: %v %v", requirement, err)
					}
				}
				if during {
					if err := storage.Atomic(filepath.Join(root, "repo-tool.conf"), []byte("Changed during adapter execution")); err != nil {
						return agents.Response{}, err
					}
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"matched_ids":["callback"]}`}, nil
			})}
			read := decisionAdapterMCP(t, ctx, loc, base)
			query := value.Map{"directory": filepath.Join(root, "pkg"), "query": "callback completion", "paths": []any{"pkg/input.go"}}
			result := read(query)
			store, err := tasks.NewRepository(loc, repository, root)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			if during {
				if result["isError"] != true || calls.Load() != 1 || len(value.Obj(manifest["entries"])) != 1 {
					t.Fatal("changed scoped prerequisite was accepted", result, manifest, calls.Load())
				}
				for _, raw := range value.Obj(manifest["entries"]) {
					claim := value.Obj(value.Obj(raw)["claim"])
					ref := value.Obj(claim["stale_result"])
					if !value.Text(claim["id"]) || ref == nil {
						t.Fatal("MCP acceptance discarded original stale claim", raw)
					}
					saved, err := storage.Read(filepath.Join(store.Root, "results", value.String(ref["file"])))
					if err != nil || !value.Text(saved["original"]) || !value.Text(value.Obj(saved["native_receipt"])["taskId"]) {
						t.Fatal("MCP acceptance lost original receipt", saved, err)
					}
				}
				if again := read(query); again["isError"] != true || calls.Load() != 1 {
					t.Fatal("MCP replayed active stale claim", again, calls.Load())
				}
				after, err := store.Read()
				if err != nil || !value.Equal(after, manifest) {
					t.Fatal("MCP stale read changed claims/budgets", after, err)
				}
				return
			}
			if result["isError"] == true || calls.Load() != 1 {
				t.Fatal("readable scoped prerequisite failed", result, calls.Load())
			}
			if again := read(query); again["isError"] == true || calls.Load() != 1 {
				t.Fatal("MCP did not reuse current scoped evidence", again, calls.Load())
			}
			setupWrite(t, root, "upstream-tool.conf", "Changed upstream prerequisite")
			if refreshed := read(query); refreshed["isError"] == true || calls.Load() != 2 {
				t.Fatal("MCP reused stale upstream prerequisite evidence", refreshed, calls.Load())
			}
			after, err := store.Read()
			if err != nil || len(value.Obj(after["entries"])) != 1 || !value.Equal(after["runs"], manifest["runs"]) {
				t.Fatal("MCP changed task identity or budget contract", after, err)
			}
			for key, raw := range value.Obj(manifest["entries"]) {
				prior := value.Obj(raw)
				current := value.Obj(value.Obj(after["entries"])[key])
				if len(value.List(current["attempts"])) != 2 || !value.Equal(value.List(current["attempts"])[0], value.List(prior["attempts"])[0]) {
					t.Fatal("MCP refreshed evidence rewrote original attempt", current)
				}
				saved, err := store.Saved(prior)
				if err != nil || !value.Text(saved["original"]) {
					t.Fatal("MCP lost original immutable native result", saved, err)
				}
			}
			configPath, _ := loader.ScopePath(repository)
			if err := storage.Write(configPath, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "new-required-capability", "kind": "capability", "required": true, "skills": []any{config.RepoDecisions}}}}}}); err != nil {
				t.Fatal(err)
			}
			if blocked := read(query); blocked["isError"] != true || blocked["structuredContent"] != nil || calls.Load() != 2 {
				t.Fatal("MCP reused result after new scoped blocker", blocked, calls.Load())
			}
			blockedManifest, err := store.Read()
			if err != nil || !value.Equal(blockedManifest, after) {
				t.Fatal("MCP blocker changed originals or claims", blockedManifest, err)
			}
			if err := filepath.WalkDir(store.Root, func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if strings.Contains(string(data), "PRIVATE_PREREQUISITE_CONTENT_") {
					return fmt.Errorf("MCP persisted prerequisite text in %s", path)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
