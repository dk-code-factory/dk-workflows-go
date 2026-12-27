package knowledgecache

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
	"github.com/dkropachev/universal-ai-sdk/data"
)

func selectedKnowledge(summary string) value.Map {
	return value.Map{
		"selection_fingerprint": "selection-1",
		"entries": []any{value.Map{
			"record": decisions.Knowledge{ID: "reference", Revision: 1, Kind: "external-documentation", Summary: summary,
				Scope:   decisions.Scope{Statement: "Selected source", Clauses: []decisions.Clause{{RepositoryWide: true}}},
				Sources: []string{"source-1"}, Freshness: decisions.KnowledgeFreshness{ObservedAt: "2026-12-19T00:00:00Z", ValidUntil: "2099-01-01T00:00:00Z", Basis: "Explicit window"},
				Documentation: &decisions.DocumentationKnowledge{URL: "https://docs.example.test/v1", Version: "v1", ContentDigest: strings.Repeat("a", 64)}},
			"applicability": "applicable", "uncertain": []string{}, "proof": "knowledge:reference",
		}},
		"consumed_records": []any{value.Map{"id": "reference", "revision": 1, "sha256": strings.Repeat("b", 64)}},
		"authority":        "evidence only; no decision, instruction or permission",
	}
}

func cacheOpen(t *testing.T, root, repository string, selected value.Map) *Handle {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("SDK file storage is Linux-only")
	}
	// SDK file-store validation is instrumented too; keep fixture headroom
	// separate from the production ingestion deadline.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h, err := Open(ctx, root, repository, selected)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func readTool(t *testing.T, tools []agents.Tool, name, args string) any {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			out, err := tool.Execute(context.Background(), json.RawMessage(args))
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	t.Fatalf("missing tool %s", name)
	return nil
}

func cachedSummary(t *testing.T, h *Handle) string {
	t.Helper()
	raw, err := json.Marshal(readTool(t, h.Tools(), "knowledge_cache_get", `{"key":"reference"}`))
	if err != nil {
		t.Fatal(err)
	}
	var record data.Record[entry]
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	return record.Value.Record.Summary
}

func TestDescriptorHasNoStorageWorkAndCopiesInput(t *testing.T) {
	t.Parallel()
	selected := selectedKnowledge("Original")
	d, err := Describe("github.com/o/r", selected)
	if err != nil {
		t.Fatal(err)
	}
	identity := d.Identity()
	selected["selection_fingerprint"] = "changed"
	if d.Identity()["selection_fingerprint"] != "selection-1" {
		t.Fatal("descriptor retained mutable input")
	}
	identity["repository"] = "changed"
	if d.Identity()["repository"] != "github.com/o/r" {
		t.Fatal("identity map aliases descriptor")
	}
	for _, tool := range d.Tools() {
		if _, err := tool.Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
			t.Fatal("description tool unexpectedly active")
		}
	}
	first := d.Tools()
	first[0].InputSchema["type"] = "changed"
	if d.Tools()[0].InputSchema["type"] != "object" {
		t.Fatal("tool schemas alias")
	}
}

func TestCacheReusesBuildAndRetainsPinnedScope(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "cache")
	selected := selectedKnowledge("Original reference")
	first := cacheOpen(t, root, "github.com/o/r", selected)
	snapshot := first.Snapshot()
	if snapshot.ID == "" || snapshot.BuildKey == "" || len(snapshot.Manifest.Bindings) != 1 {
		t.Fatal("missing captured build evidence", snapshot)
	}
	second := cacheOpen(t, root, "github.com/o/r", selected)
	if second.Snapshot().ID != snapshot.ID || second.Snapshot().BuildKey != snapshot.BuildKey {
		t.Fatal("identical projection was rebuilt")
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	changed := cacheOpen(t, root, "github.com/o/r", selectedKnowledge("Changed reference"))
	if changed.Snapshot().ID == snapshot.ID || changed.Identity()["projection_digest"] == first.Identity()["projection_digest"] {
		t.Fatal("changed projection reused original")
	}
	if cachedSummary(t, first) != "Original reference" || cachedSummary(t, changed) != "Changed reference" {
		t.Fatal("pinned readers changed their consumed data")
	}
	if err := changed.Close(); err != nil {
		t.Fatal(err)
	}
	tools := first.Tools()
	if len(tools) != 4 {
		t.Fatal("unexpected tool set", len(tools))
	}
	for _, tool := range tools {
		if strings.Contains(tool.Name, "propos") || strings.Contains(tool.Name, "revis") {
			t.Fatal("write operation exposed", tool.Name)
		}
	}
	for _, tool := range tools {
		if tool.Name == "knowledge_cache_get" {
			if _, err := tool.Execute(context.Background(), json.RawMessage(`{"key":"reference","repository":"github.com/other/r"}`)); !errors.Is(err, data.ErrInvalidRecord) {
				t.Fatal("tool accepted cross-instance selector", err)
			}
			if _, err := tool.Execute(context.Background(), json.RawMessage(`{"key":"absent"}`)); !errors.Is(err, data.ErrNotFound) {
				t.Fatal("out of scope record became visible", err)
			}
		}
	}
	d, err := Describe("github.com/o/r", selected)
	if err != nil || d.Instructions() != first.Instructions() || !value.Equal(d.Identity(), first.Identity()) {
		t.Fatal("prepared identity differs from execution", err)
	}
	actual := first.access.Tools()
	for n, tool := range d.Tools() {
		if tool.Name != actual[n].Name || tool.Description != actual[n].Description || !value.Equal(tool.InputSchema, actual[n].InputSchema) {
			t.Fatal("descriptor differs from pinned SDK", tool.Name)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if _, err := tool.Execute(context.Background(), json.RawMessage(`{}`)); !errors.Is(err, data.ErrClosed) {
			t.Fatal("closed access remained usable", tool.Name, err)
		}
	}
	other := cacheOpen(t, root, "github.com/other/r", selected)
	if other.Snapshot().ID == snapshot.ID || value.Equal(other.Identity(), first.Identity()) {
		t.Fatal("repository identity crossed cache instances")
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := cacheOpen(t, root, "github.com/o/r", selected)
	if reopened.Snapshot().ID != snapshot.ID {
		t.Fatal("reopen repeated derived build")
	}
}

func TestCacheConcurrentReadersShareOneBuild(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("SDK file storage is Linux-only")
	}
	root := filepath.Join(t.TempDir(), "cache")
	const count = 4
	results := make(chan *Handle, count)
	errorsCh := make(chan error, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() {
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			h, err := Open(ctx, root, "github.com/o/r", selectedKnowledge("Concurrent reference"))
			if err != nil {
				errorsCh <- err
				return
			}
			results <- h
		})
	}
	close(start)
	wg.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
	var handles []*Handle
	for h := range results {
		handles = append(handles, h)
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	var snapshot data.SnapshotID
	for _, h := range handles {
		if snapshot == "" {
			snapshot = h.Snapshot().ID
		}
		if h.Snapshot().ID != snapshot {
			t.Error("concurrent readers built different snapshots")
		}
		if cachedSummary(t, h) != "Concurrent reference" {
			t.Error("wrong concurrent content")
		}
	}
}

func TestCacheEmptyProjectionAndRejectedInputs(t *testing.T) {
	t.Parallel()
	selected := selectedKnowledge("Reference")
	selected["entries"], selected["consumed_records"] = []any{}, []any{}
	h := cacheOpen(t, filepath.Join(t.TempDir(), "cache"), "github.com/o/r", selected)
	out := readTool(t, h.Tools(), "knowledge_cache_export", `{}`)
	if encoded, _ := json.Marshal(out); string(encoded) != "[]" {
		t.Fatal("empty projection gained records", string(encoded))
	}
	for _, tc := range []struct {
		name   string
		modify func(value.Map)
	}{
		{"unknown field", func(m value.Map) { m["extra"] = "unknown" }},
		{"missing fingerprint", func(m value.Map) { m["selection_fingerprint"] = "" }},
		{"null entries", func(m value.Map) { m["entries"] = nil }},
		{"oversized projection", func(m value.Map) { m["authority"] = strings.Repeat("x", decisions.PageBytes) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := selectedKnowledge("Reference")
			tc.modify(m)
			if _, err := Describe("github.com/o/r", m); err == nil {
				t.Fatal("invalid projection admitted")
			}
		})
	}
}

func TestCacheCancellationAndPrivateStorage(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "cancelled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(ctx, root, "github.com/o/r", selectedKnowledge("Reference")); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled open admitted", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("canceled open wrote storage", err)
	}
	if runtime.GOOS != "linux" {
		return
	}
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), root, "github.com/o/r", selectedKnowledge("Reference")); !errors.Is(err, data.ErrInvalidConfig) {
		t.Fatal("public cache directory admitted", err)
	}
}

func TestCacheGuardRejectsChangedDerivedEvidence(t *testing.T) {
	t.Parallel()
	d, err := Describe("github.com/o/r", selectedKnowledge("Original"))
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := ingest(context.Background(), data.IngestRequest[key, entry]{Key: d.key, Sources: []data.SourceRevision{{Content: d.content}}})
	if err != nil || len(proposal.Changes) != 1 {
		t.Fatal("deterministic ingestion failed", err)
	}
	proposal.Changes[0].Record.Sources = []data.SourceRef{{URI: "urn:dk-workflows:knowledge:" + d.key.Projection, Revision: "captured-source"}}
	review := data.ReviewRequest[key, entry]{Key: d.key, Proposal: proposal, Origin: data.Origin{InputID: inputID, RunID: "actual-run"}}
	decision, err := guard(context.Background(), review)
	if err != nil || decision.Kind != data.Accept {
		t.Fatal("exact projection rejected", decision, err)
	}
	proposal.Changes[0].Record.Value.Record.Summary = "Changed evidence"
	decision, err = guard(context.Background(), review)
	if err != nil || decision.Kind != data.Reject {
		t.Fatal("guard accepted changed evidence", decision, err)
	}
	if _, err := ingest(context.Background(), data.IngestRequest[key, entry]{Key: d.key, Sources: []data.SourceRevision{{Content: []byte("changed")}}}); !errors.Is(err, data.ErrInvalidRecord) {
		t.Fatal("ingestion accepted another projection", err)
	}
}

func TestProjectionRetentionFitsSharedStore(t *testing.T) {
	t.Parallel()
	d, err := Describe("github.com/o/r", selectedKnowledge("Original"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := d.spec()
	if err != nil {
		t.Fatal(err)
	}
	p := spec.Retention
	if p == nil || p.Budget.MaxBytes <= 0 || p.Budget.MaxBytes >= 64<<20 || p.Snapshots.Eviction != data.LeastRecentlyUsed || p.Snapshots.KeepLast < 1 || p.History.DecisionTTL <= 0 || p.Sources.UnreferencedTTL <= 0 {
		t.Fatal("derived builds must be evictable before the shared store fills", p)
	}
}

func TestOpenReaderRetriesOnlyInterruptedSharedBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		failure   error
		cancel    bool
		wantCalls int
	}{
		{"interrupted", data.ErrInterrupted, false, 2},
		{"cancelled", data.ErrInterrupted, true, 1},
		{"invalid", data.ErrInvalidRecord, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			k := key{Repository: "github.com/o/r", Projection: "original"}
			_, err := openReader(ctx, func(_ context.Context, o data.AccessOptions) (*data.Access[key, entry], error) {
				calls++
				if !value.Equal(o.Scope, scope(k)) || o.Consistency != data.Pinned || o.Freshness != data.RequireCurrent {
					t.Fatal("changed reader scope or freshness", o)
				}
				if tc.cancel {
					cancel()
				}
				return nil, tc.failure
			}, k)
			if !errors.Is(err, tc.failure) || tc.wantCalls != calls {
				t.Fatal("unexpected retry or lost error", calls, err)
			}
		})
	}
}
