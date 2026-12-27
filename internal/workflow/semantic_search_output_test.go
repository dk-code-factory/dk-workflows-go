package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestSemanticSearchRetainsCompactNativeResults(t *testing.T) {
	t.Parallel()
	docs := make([]decisions.ScopeDocument, 17)
	ids := make([]string, 0, len(docs)+1)
	for i := range docs {
		docs[i] = decisions.ScopeDocument{ID: fmt.Sprintf("d-%024d", i), Text: "Potentially relevant captured behavior and scope."}
		ids = append(ids, docs[i].ID)
	}
	matches := append(append([]string{}, ids...), ids[0])
	compact, _ := value.Canonical(value.Map{"complete": true, "matched_ids": matches})
	raw, _ := value.Canonical(value.Map{"complete": true, "matched_ids": matches, "findings": []any{}, "evidence": []any{}})
	large := strings.Repeat("Repeated match rationale. ", 360)
	for _, tc := range []struct {
		name, text, structured, failure string
		provider                        agents.Provider
	}{
		{name: "Claude", text: "Original native commentary.", structured: string(compact), provider: agents.Claude},
		{name: "Codex", text: string(raw), provider: agents.Codex},
		{name: "missing Claude structured result", text: string(raw), failure: "structured output", provider: agents.Claude},
		{name: "unknown structured field", text: string(raw), structured: strings.Replace(string(compact), "{", `{"evidence":[],`, 1),
			failure: "structured output", provider: agents.Claude},
		{name: "nonstring structured ID", text: string(raw), structured: `{"complete":true,"matched_ids":[1]}`,
			failure: "structured output", provider: agents.Claude},
		{name: "nonstring raw ID", text: `{"complete":true,"matched_ids":[1],"findings":[],"evidence":[]}`,
			failure: "semantic match ID must be a string", provider: agents.Codex},
		{name: "incomplete search", structured: `{"complete":false,"matched_ids":[],"summary":"An assigned fragment could not be assessed."}`,
			failure: "investigator incomplete", provider: agents.Claude},
		{name: "raw overage remains rejected", text: large, structured: string(compact), failure: "output exceeds reserved 8 KB", provider: agents.Claude},
		{name: "structured overage remains rejected", text: string(raw), structured: `{"complete":false,"matched_ids":[],"summary":"` + large + `"}`,
			failure: "output exceeds reserved 8 KB", provider: agents.Claude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			store, err := decisions.New(loc, "github.com/o/r", "")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			var receiptID string
			base := &SDKWorker{Provider: tc.provider, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
					calls++
					if len(r.Agent.Tools) != 0 || strings.Contains(r.Agent.Instructions, "Read proof pages") ||
						strings.Contains(r.Agent.Instructions, "Decision scope objects") || !strings.Contains(r.Agent.Instructions, "plausible or uncertain") {
						return agents.Response{}, fmt.Errorf("native search gained tools or instructions outside candidate retrieval")
					}
					if tc.provider == agents.Claude {
						schema := value.Obj(r.Agent.OutputSchema)
						properties := value.Obj(schema["properties"])
						if len(properties) != 3 || schema["additionalProperties"] != false || properties["matched_ids"] == nil ||
							!value.Equal(schema["required"], []string{"complete", "matched_ids"}) {
							return agents.Response{}, fmt.Errorf("Claude search lost its closed compact result schema")
						}
					} else if r.Agent.OutputSchema != nil || !strings.Contains(r.Agent.Instructions, "empty findings and evidence arrays") {
						return agents.Response{}, fmt.Errorf("Codex search lost its compatible compact raw guidance")
					}
					return agents.Response{Text: tc.text, Structured: json.RawMessage(tc.structured)}, nil
				}),
				OnResult: func(_ Request, result agents.Result) error { receiptID = result.TaskID; return nil },
			}
			worker := DecisionInvestigator{Base: base, Store: store, Locations: loc}
			const query = "Find every potentially relevant scope."
			got, err := worker.Match(ctx, query, docs)
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) || got != nil || calls != 1 {
					t.Fatalf("expected %q for the original search result, got %v", tc.failure, err)
				}
				return
			}
			if err != nil || !value.Equal(got, ids) || calls != 1 {
				t.Fatalf("search lost valid IDs or old deduplication: %v %v", got, err)
			}
			taskRoot, err := loc.Path("tasks")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(taskRoot, "native-results", receiptID+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			sdkReceipt, err := value.Object(before)
			result := value.Obj(sdkReceipt["result"])
			if err != nil || result["text"] != tc.text {
				t.Fatalf("lost original SDK text: %v", err)
			}
			if tc.provider == agents.Claude && value.MustDigest(result["structured"]) != value.Hash(compact) {
				t.Fatal("receipt did not retain the original compact structured result")
			}

			taskStore, err := tasks.NewRepository(loc, store.Repository, "")
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := taskStore.Read()
			if err != nil {
				t.Fatal(err)
			}
			assignment := investigationID("semantic-search", value.Map{
				"semantic_identity": []any{query, value.MustDigest(docs), 0},
			})
			key := tasks.Key(taskStore.Subject, assignment, config.RepoDecisions, value.Map{})
			entry := value.Obj(value.Obj(manifest["entries"])[key])
			pin := value.Obj(value.Obj(value.Obj(entry["components"])["inputs"])["investigation"])
			captured, err := storage.Read(filepath.Join(taskStore.Root, "inputs", value.String(pin["sha256"])+".json"))
			if err != nil || !value.Equal(captured["semantic_search_delivery"], semanticSearchDeliveryVersion) {
				t.Fatal("search delivery contract was not captured", err)
			}
			if tc.provider == agents.Claude && captured["output_schema"] != value.MustDigest(investigationOutputSchema("semantic-search", nil)) {
				t.Fatal("capture did not pin the Claude schema")
			}

			worker.Start.ReuseOnly = true
			got, err = worker.Match(ctx, query, docs)
			after, readErr := os.ReadFile(path)
			if err != nil || readErr != nil || !value.Equal(got, ids) || calls != 1 || string(after) != string(before) {
				t.Fatalf("reuse rewrote the receipt or repeated search: %v %v", err, readErr)
			}
			changed := append([]decisions.ScopeDocument{}, docs...)
			changed[0].Text += " Changed source context."
			if got, err := worker.Match(ctx, query, changed); err == nil || got != nil || calls != 1 {
				t.Fatalf("changed fragments reused stale matched IDs: %v %v", got, err)
			}
		})
	}
}

func TestNativeSemanticSearchCannotAddUnknownScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	catalog, err := decisions.New(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	const source = "captured-code"
	if _, err := catalog.Capture(ctx, decisions.Source{ID: source, Kind: "code", Author: "git-blob", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Original callback code.")); err != nil {
		t.Fatal(err)
	}
	known := decisions.Decision{ID: "known-scope", Revision: 1, Constraint: "Preserve callback order.", Rationale: "Consumers observe completion.",
		UnsafeSimplification: "Swap callbacks.", Consequence: "Consumers see stale state.", Status: "provisional", Sources: []string{source},
		DiscoveredAt: "2026-12-11T12:00:00Z", Scope: decisions.Scope{Statement: "Source files.",
			Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "directory", Path: "src"}}}}}}
	if _, err := catalog.PutDecision(ctx, "", known); err != nil {
		t.Fatal(err)
	}
	worker := DecisionInvestigator{Store: catalog, Locations: loc, Base: &SDKWorker{
		Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
			return agents.Response{Structured: json.RawMessage(`{"complete":true,"matched_ids":["known-scope","unknown-scope","known-scope"]}`)}, nil
		}),
	}}
	catalog.Semantic = worker.Match
	report, err := catalog.SearchContext(ctx, decisions.Query{Paths: []string{"src/test.go"}, Query: "callback"})
	if err != nil {
		t.Fatal(err)
	}
	matches, ok := report["matches"].([]decisions.Match)
	if !ok || len(matches) != 1 || matches[0].ID != known.ID || matches[0].Status != "provisional" || matches[0].Applicability != "applicable" {
		t.Fatalf("semantic selection granted authority or accepted an unknown scope: %v", matches)
	}
}

func TestSemanticSearchRetainsDistinctBatchContents(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	store, err := decisions.New(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	base := &SDKWorker{Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
			calls++
			return agents.Response{Structured: json.RawMessage(`{"complete":true,"matched_ids":[]}`)}, nil
		})}
	w := DecisionInvestigator{Base: base, Store: store, Locations: loc}
	docs := []decisions.ScopeDocument{{ID: "a", Text: "First"}, {ID: "b"}, {ID: "c", Text: "Last"}}
	for _, text := range []string{"Original", "Changed", "Original"} {
		docs[1].Text = text
		if _, err := w.Match(t.Context(), "Find routing", docs); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("changing the middle fragment displaced the original batch", calls)
	}
}
