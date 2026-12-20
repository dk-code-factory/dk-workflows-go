package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func cacheAssignment(t *testing.T) (*SDKWorker, Request, *Runtime, *decisions.Store) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	r := &Runtime{Engine: &Engine{Config: loader}, Locations: loc, Repository: "github.com/o/r", Directory: t.TempDir()}
	s, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	saveWorkflowKnowledge(t, s, capturedDocumentationRevision(t, s, 1, "The API accepts an empty field."))
	request := Request{ID: "cache-pilot", Role: "reviewer", Inputs: value.Map{"knowledge_cache": true}, Invocation: config.Invocation{Instructions: "Inspect the API consumer."}}
	request, err = r.resolveDecisionContext(context.Background(), request, decisions.Query{Paths: []string{"src.go"}})
	if err != nil {
		t.Fatal(err)
	}
	return &SDKWorker{Provider: agents.Codex, Config: loader, Directory: r.Directory, Repository: r.Repository}, request, r, s
}

func cacheRoot(t *testing.T, worker *SDKWorker) string {
	t.Helper()
	root, err := worker.Config.Locations.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "knowledge-cache")
}

func TestKnowledgeCachePreparedDeliveryAndExecutionLifetime(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("SDK file stores require Linux")
	}
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			worker, request, _, _ := cacheAssignment(t)
			worker.Provider = provider
			original := value.MustDigest(request.Inputs)
			selected := value.Obj(request.Inputs["repository_decisions"])
			knowledge := value.Obj(selected["knowledge"])
			prepared, prompt, err := worker.Prepare(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(cacheRoot(t, worker)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("configuration inspection opened cache storage", err)
			}
			var retained agents.Tool
			worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				if native.Prompt != prompt || !value.Equal(native.Agent, prepared) {
					return agents.Response{}, errors.New("prepared and executed assignments differ")
				}
				payload, err := value.Object([]byte(native.Prompt))
				if err != nil {
					return agents.Response{}, err
				}
				delivered := value.Obj(value.Obj(value.Obj(payload["inputs"])["repository_decisions"])["knowledge"])
				if _, inline := delivered["entries"]; inline || !value.Equal(delivered["consumed_records"], knowledge["consumed_records"]) || delivered["selection_fingerprint"] != knowledge["selection_fingerprint"] || delivered["authority"] != knowledge["authority"] {
					return agents.Response{}, fmt.Errorf("cache changed consumed evidence: %v", delivered)
				}
				if value.Obj(delivered["delivery"]) == nil || !strings.Contains(native.Agent.Instructions, "knowledge_cache_get") {
					return agents.Response{}, errors.New("cache delivery lacks identity or tool instructions")
				}
				count := 0
				for _, tool := range native.Agent.Tools {
					if strings.HasPrefix(tool.Name, "knowledge_cache_") {
						count++
					}
					if tool.Name == "knowledge_cache_get" {
						retained = tool
						got, err := tool.Execute(ctx, json.RawMessage(`{"key":"api-reference"}`))
						if err != nil {
							return agents.Response{}, err
						}
						raw, err := json.Marshal(got)
						if err != nil || !strings.Contains(string(raw), "Captured API reference") || !strings.Contains(string(raw), "knowledge:api-reference") {
							return agents.Response{}, fmt.Errorf("selected evidence missing from cache: %s %v", raw, err)
						}
					}
				}
				if count != 4 || retained.Execute == nil {
					return agents.Response{}, fmt.Errorf("expected four read-only tools, got %d", count)
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["knowledge:api-reference"],"summary":"Checked cached evidence."}`}, nil
			})
			out, err := worker.Execute(context.Background(), request)
			if err != nil || !out.Complete || out.Evidence == "" {
				t.Fatal(out, err)
			}
			if original != value.MustDigest(request.Inputs) || !request.hasControllerEvidence("repository_decisions") {
				t.Fatal("delivery mutated original consumed-input identity")
			}
			if _, err := retained.Execute(context.Background(), json.RawMessage(`{"key":"api-reference"}`)); err == nil {
				t.Fatal("cache access remained active after native execution")
			}
		})
	}
}

func TestKnowledgeCacheOptInAndControllerProvenance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		flag      any
		trusted   bool
		wantError bool
	}{
		{name: "default inline", trusted: true},
		{name: "disabled", flag: false, trusted: true},
		{name: "invalid opt in", flag: "true", trusted: true, wantError: true},
		{name: "caller supplied selection", flag: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			worker, original, _, _ := cacheAssignment(t)
			request := original
			request.Inputs = value.Merge(original.Inputs, value.Map{})
			delete(request.Inputs, "knowledge_cache")
			if tc.flag != nil {
				request.Inputs["knowledge_cache"] = tc.flag
			}
			if !tc.trusted {
				request.controllerEvidence = nil
			}
			cfg, prompt, err := worker.Prepare(context.Background(), request)
			if (err != nil) != tc.wantError {
				t.Fatal("unexpected preparation", err)
			}
			if !tc.wantError {
				if !strings.Contains(prompt, "Captured API reference") {
					t.Fatal("default inline delivery changed")
				}
				for _, tool := range cfg.Tools {
					if strings.HasPrefix(tool.Name, "knowledge_cache_") {
						t.Fatal("disabled cache exposed a tool")
					}
				}
			}
			if _, err := os.Stat(cacheRoot(t, worker)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preparation wrote cache storage", err)
			}
		})
	}
}

func TestKnowledgeCacheLargeSelectedRecord(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("SDK file stores require Linux")
	}
	for _, size := range []int{3000, 5000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			worker, request, r, s := cacheAssignment(t)
			k := capturedDocumentationRevision(t, s, 2, "A captured API reference.")
			k.Summary = strings.Repeat("x", size)
			saveWorkflowKnowledge(t, s, k)
			request, err := r.resolveDecisionContext(context.Background(), request, decisions.Query{Paths: []string{"src.go"}})
			if err != nil {
				t.Fatal("controller rejected the regression fixture", err)
			}
			worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				for _, tool := range native.Agent.Tools {
					if tool.Name != "knowledge_cache_get" {
						continue
					}
					got, err := tool.Execute(ctx, json.RawMessage(`{"key":"api-reference"}`))
					if err != nil {
						return agents.Response{}, err
					}
					encoded, err := json.Marshal(got)
					if err != nil || len(encoded) > decisions.PageBytes {
						return agents.Response{}, fmt.Errorf("oversized cache response: %d %v", len(encoded), err)
					}
					cached, err := value.Object(encoded)
					if err != nil || value.Obj(value.Obj(cached["value"])["record"])["summary"] != k.Summary {
						return agents.Response{}, errors.New("cache lost the original large summary")
					}
					return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["knowledge:api-reference"],"summary":"Read full selected record."}`}, nil
				}
				return agents.Response{}, errors.New("cache reader was not installed")
			})
			if out, err := worker.Execute(context.Background(), request); err != nil || !out.Complete {
				t.Fatal("valid selected knowledge failed cached delivery", out, err)
			}
		})
	}
}

func TestKnowledgeCacheEncodedLimitFailsBeforeNativeWork(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("SDK file stores require Linux")
	}
	worker, request, r, s := cacheAssignment(t)
	k := capturedDocumentationRevision(t, s, 2, "A captured API reference.")
	k.Summary = strings.Repeat("<", 3000)
	saveWorkflowKnowledge(t, s, k)
	request, err := r.resolveDecisionContext(context.Background(), request, decisions.Query{Paths: []string{"src.go"}})
	if err != nil {
		t.Fatal("controller rejected canonical projection", err)
	}
	original := value.MustDigest(request.Inputs)
	inline := request
	inline.Inputs = value.Merge(request.Inputs, value.Map{"knowledge_cache": false})
	if _, prompt, err := worker.Prepare(context.Background(), inline); err != nil || !strings.Contains(prompt, k.Summary) {
		t.Fatal("inline delivery lost original evidence", err)
	}
	called := false
	worker.Backend = leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		called = true
		return agents.Response{}, errors.New("native work must not start")
	})
	if out, err := worker.Execute(context.Background(), request); err == nil || out.Complete || called {
		t.Fatal("oversized encoded record reached native work or claimed success", out, err, called)
	}
	if original != value.MustDigest(request.Inputs) || !request.hasControllerEvidence("repository_decisions") {
		t.Fatal("encoded-limit failure changed original evidence")
	}
}

func TestKnowledgeCacheSelectedChangesAndFreshness(t *testing.T) {
	t.Parallel()
	worker, request, r, s := cacheAssignment(t)
	_, before, err := worker.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	saveWorkflowKnowledge(t, s, capturedDocumentationRevision(t, s, 2, "The API requires a nonempty field."))
	fresh, err := r.resolveDecisionContext(context.Background(), request, decisions.Query{Paths: []string{"src.go"}})
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := worker.Prepare(context.Background(), fresh)
	if err != nil || before == after {
		t.Fatal("changed selected knowledge reused prior delivery identity", err)
	}
	// The controller's original freshness gate remains in front of the cache.
	expired := capturedDocumentationRevision(t, s, 3, "Unavailable current evidence.")
	expired.Freshness.ObservedAt = "2020-01-01T00:00:00Z"
	expired.Freshness.ValidUntil = "2020-01-02T00:00:00Z"
	saveWorkflowKnowledge(t, s, expired)
	if _, err := r.resolveDecisionContext(context.Background(), request, decisions.Query{Paths: []string{"src.go"}}); err == nil {
		t.Fatal("historical cache identity bypassed expired knowledge")
	}
	// Mutating even a selected projection after controller validation fails closed.
	request.Inputs = value.Merge(request.Inputs, value.Map{})
	value.Obj(value.Obj(request.Inputs["repository_decisions"])["knowledge"])["entries"] = []any{}
	if _, _, err := worker.Prepare(context.Background(), request); err == nil {
		t.Fatal("changed controller projection reached cache preparation")
	}
}
