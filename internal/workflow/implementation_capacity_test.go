package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func addCapacityDecision(t *testing.T, r *Runtime, id string) {
	t.Helper()
	if r.Engine == nil {
		r.Engine = &Engine{Config: config.Loader{Locations: r.Locations}}
	}
	store, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Capture(context.Background(), decisions.Source{ID: id, Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte("Preserve callback order "+id)); err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: id, Revision: 1, Constraint: "Preserve callback order " + id, Rationale: "Callers observe order", UnsafeSimplification: "Swap callbacks", Consequence: "Wrong callback result", Scope: decisions.Scope{Statement: "Selected implementation", Clauses: []decisions.Clause{{RepositoryWide: true}}}, Status: "provisional", Sources: []string{id}, DiscoveredAt: "2026-12-15T00:00:00Z"}
	if _, err = store.PutDecision(context.Background(), "", d); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[id] = "accepted"; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestManagedImplementationSingleNativeSlotCurrentSemanticReuse(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.sdk.Concurrency = 1
	addCapacityDecision(t, f.runtime, "nonempty-current")
	run := productionSiblingRunner(t, f)
	backend := f.sdk.Backend
	var active, maximum, semantic atomic.Int32
	f.sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old && !maximum.CompareAndSwap(old, n); old = maximum.Load() {
		}
		if strings.Contains(native.Prompt, `"role":"repository-decision-semantic-search"`) {
			semantic.Add(1)
		}
		return backend.Run(ctx, native, nil)
	})
	request := siblingRequest(f, "implementation-single-slot", "modify.go")
	first, err := run(request, []fileEffect{allImplementationEffects()[1]})
	if err != nil || !first.Complete || semantic.Load() != 1 || maximum.Load() != 1 {
		t.Fatal(first, err, "semantic/max", semantic.Load(), maximum.Load())
	}
	rows, err := f.store.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal(rows, err)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	paid := f.nativeCalls
	// Fresh Runtime.Bind/RefreshConsumedContext and tools see the same current
	// nonempty catalog; semantic reuse must not reserve another native slot.
	out, err := run(request, nil)
	if err != nil || !out.Complete || !out.Reused || f.nativeCalls != paid || !value.Equal(first.NativeEvidence, out.NativeEvidence) {
		t.Fatal(out, err, f.nativeCalls, paid)
	}
	after, err := f.store.Read()
	if err != nil || !value.Equal(before, after) {
		t.Fatal("reused original changed", err)
	}
}

func TestManagedImplementationSingleSlotDefersRequiredSemanticEvidence(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.sdk.Concurrency = 1
	addCapacityDecision(t, f.runtime, "original-current")
	run := productionSiblingRunner(t, f)
	var active, maximum, semantic atomic.Int32
	backend := f.sdk.Backend
	f.sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old && !maximum.CompareAndSwap(old, n); old = maximum.Load() {
		}
		if strings.Contains(native.Prompt, `"role":"repository-decision-semantic-search"`) {
			semantic.Add(1)
		}
		return backend.Run(ctx, native, nil)
	})
	changed := false
	f.beforeEffect = func(context.Context, agents.Request, agents.Tool, fileEffect) error {
		if !changed {
			changed = true
			addCapacityDecision(t, f.runtime, "new-current")
		}
		return nil
	}
	out, err := run(siblingRequest(f, "implementation-deferred", "modify.go"), []fileEffect{allImplementationEffects()[1]})
	if err == nil || out.Complete || !strings.Contains(err.Error(), "separate") || !changed || maximum.Load() != 1 || semantic.Load() != 2 {
		t.Fatal(out, err, "semantic/max", semantic.Load(), maximum.Load())
	}
	rows, readErr := f.store.SourceEdits("")
	if readErr != nil || len(rows) != 0 || f.calls != 1 {
		t.Fatal("failed tool applied or replayed", rows, readErr, f.calls)
	}
	// The exact deferred semantic task finished independently after the editor;
	// current refresh can reuse it, while the editor remains failed and retained.
	request := siblingRequest(f, "implementation-deferred", "modify.go")
	request, readErr = f.runtime.selectDecisionContext(context.Background(), request)
	if readErr != nil || semantic.Load() != 2 || len(value.List(value.Obj(request.Inputs["repository_decisions"])["commitments"])) == 0 {
		t.Fatal("deferred current evidence unavailable", request, readErr, semantic.Load())
	}
	manifest, readErr := f.store.Read()
	if readErr != nil {
		t.Fatal(readErr)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[tasks.Key(f.store.Subject, request.ID, "dk-workflows-go:leaf", nil)])
	if len(value.List(entry["attempts"])) != 1 {
		t.Fatal("deferred evidence minted editor attempts", entry)
	}
	claim := value.String(value.Obj(entry["claim"])["id"])
	if claim == "" {
		t.Fatal("deferred editor lost original recovery claim", entry)
	}
	f.managed.Start.Recover = claim
	// Changed consumed guidance requires an explicit new retained cycle too.
	f.managed.Start.Cycle = tasks.ID()
	recovered, err := run(siblingRequest(f, "implementation-deferred", "modify.go"), []fileEffect{allImplementationEffects()[1]})
	if err != nil || !recovered.Complete || f.calls != 2 || semantic.Load() != 2 || maximum.Load() != 1 {
		t.Fatal("explicit editor recovery could not use completed semantic evidence", recovered, err, f.calls, semantic.Load(), maximum.Load())
	}
	current, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	attempts := value.List(value.Obj(value.Obj(current["entries"])[tasks.Key(f.store.Subject, request.ID, "dk-workflows-go:leaf", nil)])["attempts"])
	if len(attempts) != 2 || value.Obj(attempts[0])["id"] != claim {
		t.Fatal("explicit recovery reset original editor history", attempts)
	}
	rows, err = f.store.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal(rows, err)
	}
}

func TestDecisionInvestigatorCachedReuseAtSaturatedCapacityAndCancellation(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.sdk.Concurrency = 1
	run := productionSiblingRunner(t, f)
	addCapacityDecision(t, f.runtime, "nonempty")
	if out, err := run(siblingRequest(f, "implementation-capacity", "modify.go"), nil); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	store, err := f.runtime.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	investigator := f.runtime.DecisionWorker.copy()
	investigator.Store = store
	input := value.Map{"query": "fixed bounded semantic request", "documents": []any{}, "semantic_identity": "capacity-fixture"}
	if _, err = investigator.Investigate(context.Background(), "semantic-search", input); err != nil {
		t.Fatal(err)
	}
	manifest, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := tasks.Key(f.store.Subject, investigationID("semantic-search", input), config.RepoDecisions, value.Map{})
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	components := value.Obj(entry["components"])
	if components == nil {
		t.Fatal("missing original semantic capture", manifest)
	}
	pin := tasks.Capture{Key: key, Subject: f.store.Subject, Components: components, Fingerprint: value.MustDigest(components), Cacheable: true}
	wrong := pin
	wrong.Fingerprint = value.Hash([]byte("changed runtime proof"))
	investigator.capturePin = &wrong
	if _, err = investigator.Investigate(context.Background(), "semantic-search", input); err == nil || !strings.Contains(err.Error(), "preparation changed") {
		t.Fatal("deferred proof rebound", err)
	}
	retained, err := f.store.Read()
	if err != nil || !value.Equal(retained, manifest) {
		t.Fatal("rejected deferred proof changed original allowances", err)
	}
	investigator.capturePin = &pin
	paid := f.nativeCalls
	release, err := f.sdk.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = investigator.Investigate(ctx, "semantic-search", input); err != nil || f.nativeCalls != paid {
		t.Fatal("cached evidence waited for occupied capacity", err)
	}
	changed := value.Merge(input, value.Map{"query": "new bounded semantic request", "semantic_identity": "capacity-miss"})
	investigator.capturePin = nil
	blocked, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	if _, err = investigator.Investigate(blocked, "semantic-search", changed); !errors.Is(err, context.DeadlineExceeded) || f.nativeCalls != paid {
		t.Fatal("saturated new work bypassed capacity/cancellation", err, f.nativeCalls, paid)
	}
}

func TestDevelopmentImplementationSingleSlotNonemptySemanticCatalog(t *testing.T) {
	// Whole-development native/capture fixtures run before the parallel wave so
	// their unchanged bounded wait does not measure unrelated fixture contention.
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
	f.beforeDevelop = func(r *Runtime) {
		r.Engine.Worker.(*ManagedWorker).Worker.(*SDKWorker).Concurrency = 1
		addCapacityDecision(t, r, "development-current")
	}
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["prerequisite"] != "draft" || f.calls[f.id+"/implementation"] != 1 {
		t.Fatal(status, err, f.calls)
	}
	rows, err := f.last.Effects.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal(rows, err)
	}
	manifest, err := f.last.Effects.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err = checkDevelopmentRuntimeClaims(manifest, value.Map{"kind": "file", "sha256": value.Hash([]byte("universal-ai-sdk-native-v2\n")), "executable": false, "link": nil}); err != nil {
		t.Fatal(err)
	}

}

func TestManagedImplementationCanceledDeferredSemanticDoesNotStartNative(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newImplementationFixture(t)
	f.sdk.Concurrency = 1
	addCapacityDecision(t, f.runtime, "original-current")
	run := productionSiblingRunnerContext(t, f, ctx)
	var semantic atomic.Int32
	backend := f.sdk.Backend
	f.sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		if strings.Contains(native.Prompt, `"role":"repository-decision-semantic-search"`) {
			semantic.Add(1)
		}
		return backend.Run(ctx, native, nil)
	})
	f.beforeEffect = func(ctx context.Context, native agents.Request, tool agents.Tool, effect fileEffect) error {
		addCapacityDecision(t, f.runtime, "new-current")
		raw, _ := json.Marshal(effect)
		_, err := tool.Execute(ctx, raw)
		cancel()
		return err
	}
	out, err := run(siblingRequest(f, "implementation-canceled-deferred", "modify.go"), []fileEffect{allImplementationEffects()[1]})
	if err == nil || out.Complete || semantic.Load() != 1 || f.calls != 1 {
		t.Fatal("canceled deferral started/replayed native work", out, err, semantic.Load(), f.calls)
	}
	rows, readErr := f.store.SourceEdits("")
	if readErr != nil || len(rows) != 0 {
		t.Fatal("canceled deferral changed source", rows, readErr)
	}
}

func TestNativeSemanticDeferralIsBoundedDeduplicatedAndPinned(t *testing.T) {
	t.Parallel()
	r := &nativeReservation{}
	calls := 0
	run := func(context.Context) error { calls++; return nil }
	if err := r.deferInvestigation("original-proof", run); err != nil {
		t.Fatal(err)
	}
	if err := r.deferInvestigation("original-proof", run); err != nil {
		t.Fatal(err)
	}
	if err := r.deferInvestigation("different-proof", run); err == nil {
		t.Fatal("unbounded/rebound semantic queue")
	}
	if err := r.drain(context.Background()); err == nil || calls != 1 {
		t.Fatal("editor lost explicit refresh or semantic work duplicated", err, calls)
	}
	if err := r.drain(context.Background()); err != nil || calls != 1 {
		t.Fatal("terminal deferral replayed", err, calls)
	}
	if err := r.deferInvestigation("original-proof", run); err == nil {
		t.Fatal("terminal invocation admitted late semantic work")
	}
}

func TestImplementationFixtureRuntimeChangeInvalidatesReuse(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	first, err := f.execute()
	if err != nil || !first.Complete {
		t.Fatal(first, err)
	}
	// The small explicit fixture runtime still participates in every fresh capture.
	if err = os.Chmod(f.fixtureRuntime, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(f.fixtureRuntime, []byte("changed-offline-runtime-v2\n"), 0444); err != nil {
		t.Fatal(err)
	}
	out, err := f.execute()
	if err == nil || out.Complete || out.Reused || f.calls != 1 {
		t.Fatal("changed explicit runtime reused/replayed", out, err, f.calls)
	}
}

// Check the required descriptor for each expected native claim, not only any
// descriptor that happens to remain present in the manifest.
func checkDevelopmentRuntimeClaims(manifest value.Map, want value.Map) error {
	seen := map[string]bool{"semantic": false, "implementation": false, "preparation": false}
	for _, raw := range value.Obj(manifest["entries"]) {
		components := value.Obj(value.Obj(raw)["components"])
		task := value.String(value.Obj(components["task"])["id"])
		kind, key := "", "go_runtime"
		switch {
		case strings.Contains(task, "semantic-search"):
			kind, key = "semantic", "runtime"
		case strings.HasSuffix(task, "/implementation"):
			kind = "implementation"
		case strings.HasSuffix(task, "/commit-preparation"):
			kind = "preparation"
		default:
			continue
		}
		resources := value.Obj(value.Obj(components["skill"])["resources"])
		descriptor, exists := resources[key]
		if !exists || len(value.Obj(descriptor)) == 0 || !value.Equal(descriptor, want) {
			return fmt.Errorf("%s native claim lacks its exact %s descriptor", kind, key)
		}
		seen[kind] = true
	}
	for kind, exists := range seen {
		if !exists {
			return fmt.Errorf("missing %s native claim", kind)
		}
	}
	return nil
}
func TestDevelopmentRuntimeClaimAssertionRejectsMissingAndMismatchedDescriptors(t *testing.T) {
	t.Parallel()
	want := value.Map{"kind": "file", "sha256": value.Hash([]byte("fixture runtime")), "executable": false, "link": nil}
	entries := value.Map{}
	for kind, task := range map[string]string{"semantic": "repository-decisions/semantic-search", "implementation": "request/implementation", "preparation": "request/commit-preparation"} {
		key := "go_runtime"
		if kind == "semantic" {
			key = "runtime"
		}
		entries[kind] = value.Map{"components": value.Map{"task": value.Map{"id": task}, "skill": value.Map{"resources": value.Map{key: want}}}}
	}
	good := value.Map{"entries": entries}
	if e := checkDevelopmentRuntimeClaims(good, want); e != nil {
		t.Fatal(e)
	}
	for kind := range entries {
		for _, change := range []string{"missing", "empty", "mismatch", "wrong-key", "missing-claim"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				bad := value.Obj(value.Clone(good))
				badEntries := value.Obj(bad["entries"])
				if change == "missing-claim" {
					delete(badEntries, kind)
				} else {
					resources := value.Obj(value.Obj(value.Obj(value.Obj(badEntries[kind])["components"])["skill"])["resources"])
					key := "go_runtime"
					if kind == "semantic" {
						key = "runtime"
					}
					switch change {
					case "missing":
						delete(resources, key)
					case "empty":
						resources[key] = value.Map{}
					case "mismatch":
						resources[key] = value.Map{"kind": "file", "sha256": value.Hash([]byte("different"))}
					case "wrong-key":
						delete(resources, key)
						resources[map[string]string{"runtime": "go_runtime", "go_runtime": "runtime"}[key]] = want
					}
				}
				if e := checkDevelopmentRuntimeClaims(bad, want); e == nil {
					t.Fatal("broken native descriptor passed", kind, change)
				}
			})
		}
	}
}
