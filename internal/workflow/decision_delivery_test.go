package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDecisionAssignmentOverflowUsesBoundedExactDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newIssueAlternativeFixture(t)
	loader := config.Loader{Locations: f.loc}
	runtime := Runtime{Locations: f.loc, Directory: f.dir, Repository: "github.com/o/r", Engine: &Engine{Config: loader}}
	store, err := runtime.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	const checked = "2026-12-15T00:00:00Z"
	for _, id := range []string{"support", "counter", "history", "unassigned"} {
		source := decisions.Source{ID: id, Kind: "user", Author: "user:fixture", CheckedAt: checked}
		if id == "history" {
			source.Path = "other.go"
		}
		if _, err := store.Capture(ctx, source, []byte("Proof "+id)); err != nil {
			t.Fatal(err)
		}
	}
	exact := map[string]decisions.Decision{}
	for i := range 13 {
		id := fmt.Sprintf("decision-%02d", i)
		d := decisions.Decision{ID: id, Revision: 1, Status: "provisional", Constraint: id + ": " + strings.Repeat("Preserve exact fixture behavior. ", 20),
			Rationale: "Private full decision detail " + id, UnsafeSimplification: "Drop formatting normalization", Consequence: "Changes exact result bytes",
			Scope:   decisions.Scope{Statement: "Exact fixture path", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: "first.go"}}, Conditions: []string{"fixture format is active"}}}},
			Sources: []string{"support"}, Counterevidence: []string{"counter"}, HistoricalSources: []string{"history"}, DiscoveredAt: checked}
		if _, err := store.PutDecision(ctx, "", d); err != nil {
			t.Fatal(err)
		}
		exact[id] = d
	}
	if _, err := store.Update(ctx, "", func(c *decisions.Catalog) error {
		for id := range exact {
			c.Coverage.Candidates[id] = "accepted"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	q := decisions.Query{Paths: []string{"first.go"}}
	public, err := store.ResolveContext(ctx, q)
	if err != nil || public["requires_paging"] != true || value.Int(public["count"]) != len(exact) || len(value.List(public["commitments"])) != 0 {
		t.Fatalf("public selection stopped paging overflow: %v (%v)", public, err)
	}
	request, err := runtime.resolveDecisionContext(ctx, Request{ID: "assessment", Role: "reviewer"}, q)
	if err != nil || request.decisionDelivery == nil {
		t.Fatalf("complete selection failed before delivery: %v", err)
	}
	selected := value.Obj(request.Inputs["repository_decisions"])
	if len(value.List(selected["commitments"])) != len(exact) || selected["delivery"] != nil {
		t.Fatal("private selection lost original commitments")
	}
	worker := &SDKWorker{Provider: agents.Codex, Model: "gpt-fixture", Directory: f.dir, Config: loader}
	prepared, prompt, err := worker.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := value.Object([]byte(prompt))
	if err != nil {
		t.Fatal(err)
	}
	wire := value.Obj(value.Obj(payload["inputs"])["repository_decisions"])
	pages := value.List(value.Obj(wire["delivery"])["pages"])
	if len(pages) < 2 || wire["commitments"] != nil || wire["selection_fingerprint"] != selected["selection_fingerprint"] || strings.Contains(prompt, "Private full decision detail") {
		t.Fatal("native delivery omitted pages or repeated the complete private selection")
	}
	seen := map[string]bool{}
	for index, page := range pages {
		encoded, err := value.Canonical(page)
		if err != nil || len(encoded) > decisions.PageBytes || value.Int(value.Obj(page)["index"]) != index+1 {
			t.Fatalf("decision page %d exceeds or violates its delivery bound: %d (%v)", index+1, len(encoded), err)
		}
		for _, raw := range value.List(value.Obj(page)["commitments"]) {
			row := value.Obj(raw)
			id := value.String(row["id"])
			d, exists := exact[id]
			if !exists || seen[id] || value.Int(row["revision"]) != d.Revision || row["status"] != d.Status || row["constraint"] != d.Constraint || row["applicability"] != "uncertain" || !value.Equal(row["scope"], value.Clone(d.Scope)) || !value.Equal(row["sources"], d.Sources) || !value.Equal(row["counterevidence"], d.Counterevidence) || !value.Equal(row["historical_sources"], d.HistoricalSources) {
				t.Fatalf("assigned row %q dropped or changed governing fields", id)
			}
			seen[id] = true
		}
	}
	if len(seen) != len(exact) || len(prepared.Tools) != 1 || prepared.Tools[0].Name != "read_assigned_decision" {
		t.Fatalf("delivered %d of %d commitments or an incorrect read capability", len(seen), len(exact))
	}
	const retainedInstructions = " Inputs.repository_decisions.delivery.pages contains every selected commitment and its exact scope, status, applicability and proof handles. Account for all pages. Use read_assigned_decision with kind=decision and the exact selected decision ID for its full captured record, or kind=proof and an exact assigned source ID for captured evidence. Follow next_offset. Neither a source reference nor a read grants action permission."
	const retainedToolDescription = "Read a full assigned decision record or its captured proof in bounded pages. Proofs default to exact GitHub statement text where available. Set raw=true for the original proof object. Follow next_offset with the same kind and raw setting."
	if !strings.HasSuffix(prepared.Instructions, retainedInstructions) || prepared.Tools[0].Description != retainedToolDescription {
		t.Fatal("retained assignment decision read instructions changed")
	}
	read := prepared.Tools[0].Execute
	proof, err := read(ctx, json.RawMessage(`{"kind":"proof","id":"history","offset":0}`))
	if err != nil || value.Obj(proof)["data"] != base64.StdEncoding.EncodeToString([]byte("Proof history")) {
		t.Fatalf("selected historical proof missing: %v (%v)", proof, err)
	}
	full, err := read(ctx, json.RawMessage(`{"kind":"decision","id":"decision-00","offset":0}`))
	details := value.String(value.Obj(full)["data"])
	if err != nil || !strings.Contains(details, exact["decision-00"].Rationale) || value.Hash([]byte(details)) != value.Obj(full)["sha256"] {
		t.Fatalf("exact selected detail unavailable: %v", err)
	}
	for _, denied := range []string{`{"kind":"proof","id":"unassigned","offset":0}`, `{"kind":"decision","id":"not-selected","offset":0}`, `{"kind":"decision","id":"decision-00","offset":999999}`} {
		if _, err := read(ctx, json.RawMessage(denied)); err == nil {
			t.Fatal("assigned decision tool accepted an unbound ID or offset")
		}
	}
	bound := request
	bound.Binding = &StageBinding{Paths: &q.Paths}
	boundAgent, _, err := worker.Prepare(ctx, bound)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := boundAgent.Tools[0].Execute(ctx, json.RawMessage(`{"kind":"proof","id":"history","offset":0}`)); err == nil {
		t.Fatal("pinned proof opened a path outside the stage source binding")
	}
	testRetainedDecisionDeliveryCompletion(t, worker, runtime, q, selected)
	request.Inputs["fixture_extra"] = strings.Repeat("extra", decisions.TargetContext)
	backendCalls := 0
	worker.Backend = leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		backendCalls++
		return agents.Response{}, nil
	})
	if _, err := worker.Execute(ctx, request); err == nil || !strings.Contains(err.Error(), "assignment exceeds fresh-worker target context") || backendCalls != 0 {
		t.Fatalf("oversized aggregate entered the native backend or failed the wrong gate: %v (%d calls)", err, backendCalls)
	}
	if _, err := store.Update(ctx, "", func(c *decisions.Catalog) error {
		c.Coverage.Candidates["decision-00"] = "verify"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.resolveDecisionContext(ctx, Request{Role: "reviewer"}, q); err == nil || !strings.Contains(err.Error(), "await independent assessment") {
		t.Fatalf("overflow bypassed the independent assessment gate: %v", err)
	}
	conflict := exact["decision-00"]
	conflict.Revision++
	conflict.Status = "conflicting"
	if _, err := store.PutDecision(ctx, "", conflict); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.resolveDecisionContext(ctx, Request{Role: "reviewer"}, q); err == nil || !strings.Contains(err.Error(), "unresolved repository decision contradiction") {
		t.Fatalf("overflow bypassed the unresolved contradiction gate: %v", err)
	}
}

func testRetainedDecisionDeliveryCompletion(t *testing.T, worker *SDKWorker, runtime Runtime, q decisions.Query, selected value.Map) {
	t.Helper()
	ctx := context.Background()
	store, err := tasks.NewImplementationStore(runtime.Locations, runtime.Repository, "", runtime.Directory)
	if err != nil {
		t.Fatal(err)
	}
	definition := LeafDefinition{Store: store, Directory: runtime.Directory, Repository: runtime.Repository, Config: worker.Config, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return worker.ExecutionIdentity(r, "offline decision delivery"), nil
	}, Refresh: func(ctx context.Context, r Request) (Request, error) {
		return runtime.resolveDecisionContext(ctx, r, q)
	}}
	primary, checks := 0, 0
	worker.Backend = leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
		if strings.Contains(request.Prompt, "Private full decision detail") {
			return agents.Response{}, fmt.Errorf("native request repeated private decision records")
		}
		if !strings.Contains(request.Prompt, `"completion_only":true`) {
			primary++
			return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"primary checklist omitted"}`}, nil
		}
		checks++
		if !strings.Contains(request.Prompt, `"delivery_reference":"inputs.repository_decisions"`) {
			return agents.Response{}, fmt.Errorf("completion request lost its pinned decision reference")
		}
		return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":["original"],"summary":"checked retained completion"}`)}, nil
	})
	run := strings.Repeat("a", 32)
	managed := &ManagedWorker{Worker: worker, Store: store, Spec: definition.Spec, Start: tasks.StartOptions{Run: run, Cycle: run}}
	request := Request{ID: "retained-assessment", Role: "reviewer", Inputs: value.Map{}}
	_, capture, _, err := managed.prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.CapturedAssignment(capture)
	if err != nil || !value.Equal(value.Obj(value.Obj(saved["request"])["inputs"])["repository_decisions"], selected) {
		t.Fatal("managed capture omitted the exact original selection", err)
	}
	if out, err := managed.Execute(ctx, request); out.Complete || primary != 1 || checks != 0 {
		t.Fatalf("expected one retained primary completion prerequisite: %v", err)
	}
	if out, err := managed.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request); err != nil || !out.Complete || primary != 1 || checks != 1 {
		t.Fatalf("bounded completion recovery did not reuse the original primary receipt: %v", err)
	}
	after, err := store.CapturedAssignment(capture)
	if err != nil || !value.Equal(saved, after) {
		t.Fatal("bounded completion recovery rewrote the original captured assignment", err)
	}
}

func TestFocusedComparisonDecisionReadsPreserveExactRawEvidence(t *testing.T) {
	t.Parallel()
	const id = "fixture-decision"
	decision := value.Map{
		"id": id, "revision": 2, "status": "confirmed",
		"constraint": "Preserve the whole constraint.", "scope": value.Map{"statement": "Test fixture."},
		"sources": []any{"selected-proof"}, "counterevidence": []any{"other-proof"},
		"rationale": "Retain the failure signal.", "unsafe_simplification": "Combine the changes.",
		"consequence": "The failure would no longer be observable.", "revision_quote": "Keep both revisions.",
	}
	record := value.Map{"decision": decision, "sources": strings.Repeat("Captured source metadata. ", 180)}
	records := map[string]value.Map{id: record}
	paths := []string{"allowed.go"}
	deliver := decisionAssignmentDelivery{sources: map[string]decisions.Source{
		"other-proof": {ID: "other-proof", Path: "out-of-scope.go"},
	}}
	focused := deliver.readTool(records, &paths, true)
	ctx := context.Background()
	defaultArgs := json.RawMessage(`{"kind":"decision","id":"fixture-decision","offset":0}`)
	raw, err := focused.Execute(ctx, defaultArgs)
	page := value.Obj(raw)
	details, decodeErr := value.Object([]byte(value.String(page["data"])))
	want := value.Map{
		"rationale": decision["rationale"], "unsafe_simplification": decision["unsafe_simplification"],
		"consequence": decision["consequence"], "revision_quote": decision["revision_quote"],
	}
	if err != nil || decodeErr != nil || page["representation"] != "decision_rationale" ||
		page["record_sha256"] != value.MustDigest(record) || !value.Equal(details, want) {
		t.Fatalf("focused page lost exact rationale or original record identity: %v, %v", err, decodeErr)
	}
	var original strings.Builder
	for offset := 0; ; {
		args, _ := value.Canonical(value.Map{"kind": "decision", "id": id, "offset": offset, "raw": true})
		raw, err := focused.Execute(ctx, args)
		page := value.Obj(raw)
		if err != nil || page["sha256"] != value.MustDigest(record) || page["representation"] != nil {
			t.Fatalf("raw page lost exact original record at byte %d: %v", offset, err)
		}
		original.WriteString(value.String(page["data"]))
		if page["next_offset"] == nil {
			break
		}
		offset = value.Int(page["next_offset"])
	}
	if data, _ := value.Canonical(record); original.String() != string(data) {
		t.Fatal("raw paging did not reconstruct the exact selected record")
	}
	for _, arg := range []string{
		`{"kind":"decision","id":"foreign","offset":0,"raw":true}`,
		`{"kind":"decision","id":"fixture-decision","offset":999}`,
		`{"kind":"proof","id":"other-proof","offset":0,"raw":true}`,
	} {
		if _, err := focused.Execute(ctx, json.RawMessage(arg)); err == nil {
			t.Fatalf("focused reader accepted an unauthorized read %s", arg)
		}
	}

	for _, focus := range []bool{false, true} {
		ctx, cancel := context.WithCancelCause(ctx)
		cfg := agents.AgentConfig{Tools: []agents.Tool{deliver.readTool(records, &paths, focus)}}
		// Simulate the controller-delivered assignment and a batch of repeated
		// decision reads while retaining the existing initial and total caps.
		if err := boundAssignment(&cfg, strings.Repeat("x", 32*1024), cancel); err != nil {
			t.Fatal(err)
		}
		var err error
		for i := 0; i < 6 && err == nil; i++ {
			_, err = cfg.Tools[0].Execute(ctx, defaultArgs)
		}
		if focus && err != nil || !focus && (err != errDeliveryContextExhausted || context.Cause(ctx) != errDeliveryContextExhausted) {
			t.Fatalf("unexpected delivery result for focused=%v: %v", focus, err)
		}
		cancel(nil)
	}
}

func TestFirstDraftDecisionDeliveryPinsOnlyUnstartedCodexImplementation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fresh-codex", "legacy-codex", "claude"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newNativeContinuationFixture(t)
			if err := f.control.Transition(ctx, "running"); err != nil {
				t.Fatal(err)
			}
			sdk := f.worker()
			sdk.Provider, sdk.Model = agents.Codex, "gpt-fixture"
			if mode == "claude" {
				sdk.Provider, sdk.Model = agents.Claude, "claude-fixture"
			}
			r := Runtime{Engine: &Engine{Lifecycle: f.control, Worker: &ManagedWorker{Worker: sdk}}}
			request := Request{ID: f.id + "/implementation", Role: "implementation", initialDevelopmentDraft: true,
				commitController: &Request{ID: f.id}, decisionDelivery: &decisionAssignmentDelivery{}}
			begin := func() {
				t.Helper()
				if _, err := f.control.Begin(ctx, request.ID, "exact-implementation", false, -1); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "legacy-codex" {
				begin()
			}
			before := sdk.ExecutionIdentity(request, "test")
			want := mode == "fresh-codex"
			pin, err := r.pinInitialDevelopmentDecisionRead(ctx, request)
			if pin != want || err != nil {
				t.Fatalf("first admission has wrong delivery pin: %t %v", pin, err)
			}
			if mode != "legacy-codex" {
				begin()
			}
			request.initialDecisionRead, err = r.pinInitialDevelopmentDecisionRead(ctx, request)
			if request.initialDecisionRead != want || err != nil {
				t.Fatalf("retained admission changed the delivery pin: %t %v", request.initialDecisionRead, err)
			}
			after := sdk.ExecutionIdentity(request, "test")
			if want {
				if after["initial_development_decision_read"] != initialDevelopmentDecisionReadVersion {
					t.Fatal("execution identity did not record the specific delivery")
				}
				delete(after, "initial_development_decision_read")
			}
			if !value.Equal(before, after) {
				t.Fatal("unrelated execution identity changed")
			}
			request.retainedCompletionCheck = true
			if sdk.ExecutionIdentity(request, "test")["initial_development_decision_read"] != nil {
				t.Fatal("first-draft decision delivery escaped into completion review")
			}
		})
	}
}

func TestPublishedReviewDecisionDeliveryFitsScopedReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	if err := f.control.Transition(ctx, "running"); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		raw, err := tasks.Git(ctx, f.directory, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	const path, published = "answer.go", "package fixture\nfunc answerLabel() string { return \"one\" }\n"
	git("init", "-q")
	if err := storage.Atomic(filepath.Join(f.directory, path), []byte(published)); err != nil {
		t.Fatal(err)
	}
	git("add", path)
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "publish")
	head := git("rev-parse", "HEAD")
	if err := storage.Atomic(filepath.Join(f.directory, path), []byte(strings.Replace(published, "one", "two", 1))); err != nil {
		t.Fatal(err)
	}
	sdk := f.worker()
	sdk.ToolsContext = func(_ context.Context, request Request) ([]agents.Tool, error) {
		return ScopedRepositoryTools(f.directory, false, request)
	}
	runtime := Runtime{Locations: f.loc, Directory: f.directory, Repository: sdk.Repository,
		Engine: &Engine{Config: f.loader, Lifecycle: f.control, Worker: &ManagedWorker{Worker: sdk}}}
	store, err := runtime.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	const sourceText = "Retain the intentionally failing first published revision."
	proofSource, err := store.Capture(ctx, decisions.Source{ID: "stage-proof", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte(sourceText))
	if err != nil {
		t.Fatal(err)
	}
	delivery := &decisionAssignmentDelivery{store: store, sources: map[string]decisions.Source{proofSource.ID: proofSource}}
	records := []any{}
	for i := range 4 {
		records = append(records, value.Map{
			"decision": value.Map{"id": fmt.Sprintf("decision-%d", i), "revision": 1, "status": "provisional",
				"constraint": "Keep the failing first revision observable.", "rationale": sourceText, "sources": []string{proofSource.ID}},
			"sources": strings.Repeat("Previously captured decision provenance. ", 92),
		})
	}
	proof := value.Map{"request": f.id}
	scope := publishedReview{id: f.id, proof: value.MustDigest(proof), evidence: value.Map{
		"requirements": value.Map{"text": strings.Repeat("Retain the supplied requirements. ", 900)},
	}}
	ctx = context.WithValue(ctx, publishedReviewKey{}, scope)
	paths := []string{path}
	template := Request{Role: "reviewer", Binding: &StageBinding{Paths: &paths}, decisionDelivery: delivery,
		development: &developmentAuthority{ID: f.id}, lifecycle: &github.LifecyclePin{Pull: github.Pull{Head: head}}}
	template = template.withControllerEvidence("head", head).
		withControllerEvidence("development_alternatives", value.Map{"proof": proof}).
		withControllerEvidence("repository_decisions", value.Map{"commitments": records, "proof_source_fingerprint": value.MustDigest(delivery.sources)})
	for slot, provider := range []agents.Provider{agents.Codex, agents.Codex, agents.Claude} {
		sdk.Provider = provider
		if provider == agents.Claude {
			sdk.Model = "claude-fixture"
		}
		request := template
		request.ID = fmt.Sprintf("%s/pr-iteration/own_pr/%d", f.id, slot)
		begin := func() {
			t.Helper()
			if _, err := f.control.Begin(ctx, request.ID, "exact-review", false, -1); err != nil {
				t.Fatal(err)
			}
		}
		// The second review already has an admitted assignment with no pin.
		if slot == 1 {
			begin()
		}
		prepared, err := runtime.bindPublishedReview(ctx, request)
		wantFocused := slot == 0
		if err != nil || prepared.publishedDecisionRead != wantFocused {
			t.Fatalf("slot %d delivery pin = %t (%v)", slot, prepared.publishedDecisionRead, err)
		}
		if slot != 1 {
			begin()
		}
		retained, err := runtime.bindPublishedReview(ctx, request)
		key := sdk.ExecutionIdentity(retained, "published-review-fixture")["published_review_decision_read"]
		if err != nil || retained.publishedDecisionRead != wantFocused || (key != nil) != wantFocused {
			t.Fatalf("slot %d changed its retained delivery pin: %v (%v)", slot, key, err)
		}
		retained.policyDelivery = policyDeliveryDigest(retained)
		agent, _, err := sdk.Prepare(ctx, retained)
		if err != nil {
			t.Fatal(err)
		}
		read := validationTool(t, agent.Tools, "read_assigned_decision")
		if !wantFocused {
			if strings.Contains(read.Description, "exact rationale") {
				t.Fatal("an unpinned review received the new default")
			}
			raw, err := read.Execute(ctx, json.RawMessage(`{"kind":"decision","id":"decision-0","offset":0}`))
			if err != nil || value.Obj(raw)["sha256"] != value.MustDigest(records[0]) || value.Obj(raw)["representation"] != nil {
				t.Fatalf("unpinned review lost the original full-record page: %v", err)
			}
			continue
		}
		result, err := validationTool(t, agent.Tools, "read_file").Execute(ctx, json.RawMessage(`{"path":"answer.go"}`))
		if err != nil || value.Obj(result)["head"] != head || value.Obj(result)["sha256"] != value.Hash([]byte(published)) {
			t.Fatalf("review did not read the exact published source: %v", err)
		}
		for _, idx := range []int{0, 1, 2, 3, 1, 2} {
			args := fmt.Appendf(nil, `{"kind":"decision","id":"decision-%d","offset":0}`, idx)
			result, err := read.Execute(ctx, args)
			if err != nil || value.Obj(result)["representation"] != "decision_rationale" || value.Obj(result)["record_sha256"] != value.MustDigest(records[idx]) {
				t.Fatalf("assigned decision %d did not fit or lost its source identity: %v", idx, err)
			}
		}
		result, err = read.Execute(ctx, json.RawMessage(`{"kind":"proof","id":"stage-proof","offset":0,"raw":true}`))
		if err != nil || value.Obj(result)["data"] != base64.StdEncoding.EncodeToString([]byte(sourceText)) {
			t.Fatalf("exact scoped proof unavailable: %v", err)
		}
		result, err = read.Execute(ctx, json.RawMessage(`{"kind":"decision","id":"decision-0","offset":0,"raw":true}`))
		if err != nil || value.Obj(result)["sha256"] != value.MustDigest(records[0]) || value.Obj(result)["representation"] != nil {
			t.Fatalf("focused review lost the original full-record page: %v", err)
		}
	}
}
