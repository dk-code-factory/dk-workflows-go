package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestContextAdmissionCountsArgumentsResponsesAndCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &DeliveryBudget{cancel: cancel}
	var calls atomic.Int32
	tool := b.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		calls.Add(1)
		return strings.Repeat("a", 7000), nil
	}})
	for ctx.Err() == nil {
		_, _ = tool.Execute(ctx, json.RawMessage(`{}`))
	}
	if calls.Load() > 8 {
		t.Fatal("tool output bypassed cumulative limit", calls.Load())
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	b2 := &DeliveryBudget{cancel: cancel2}
	tool = b2.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		t.Fatal("oversized arguments reached collector")
		return nil, nil
	}})
	if _, err := tool.Execute(ctx2, json.RawMessage(strings.Repeat("a", decisions.MaxContext))); err == nil || ctx2.Err() == nil {
		t.Fatal("oversized input admitted")
	}
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	b3 := &DeliveryBudget{cancel: cancel3}
	tool = b3.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		return strings.Repeat("a", decisions.PageBytes), nil
	}})
	if _, err := tool.Execute(ctx3, json.RawMessage(`{}`)); err == nil || ctx3.Err() == nil {
		t.Fatal("oversized serialized response admitted")
	}
}

func TestDecisionInvocationPolicyAndAdmission(t *testing.T) {
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Repository: "github.com/o/r", Directory: t.TempDir(), Engine: &Engine{Config: config.Loader{Locations: loc}}}
	s, err := r.decisionStore(value.Map{"authority": value.Map{"kinds": []any{"user"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(s.Policy.Kinds, []string{"user"}) {
		t.Fatal("invocation policy ignored", s.Policy)
	}
	_, err = r.decisions(context.Background(), Request{Invocation: config.Invocation{Skill: config.RepoDecisions, Options: value.Map{"budget": 0}}})
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal("invalid invocation options reached controller prerequisites", err)
	}
}
func TestBoundedAssignmentRejectsOversizedInstructionsBeforeNativeWork(t *testing.T) {
	var calls atomic.Int32
	w := SDKWorker{BoundedContext: true, Provider: agents.Codex, Directory: t.TempDir(), Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls.Add(1)
		return agents.Response{}, nil
	})}
	_, err := w.Execute(context.Background(), Request{Role: "repository-decision-discover", Invocation: config.Invocation{Instructions: strings.Repeat("x", decisions.MaxContext), Options: value.Map{}}})
	if err == nil || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
}
func TestDecisionInvestigatorIsolationReceiptsAndReuse(t *testing.T) {
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "AGENTS.md"), []byte("ambient instructions must not load"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := decisions.New(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: config.Loader{Locations: loc}, Backend: leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		calls.Add(1)
		payload, err := value.Object([]byte(r.Prompt))
		if err != nil || payload["role"] != "repository-decision-verify" {
			t.Fatal("investigator lost its phase role", payload, err)
		}
		if r.Agent.Directory == checkout || !strings.HasPrefix(r.Agent.Directory, s.Root) {
			t.Fatal("repository ambient guidance can bypass broker", r.Agent.Directory)
		}
		if len(r.Agent.Tools) != 10 {
			t.Fatal("expected only evidence and decision tools", len(r.Agent.Tools))
		}
		for _, tool := range r.Agent.Tools {
			if tool.Name == "read_file" || tool.Name == "write_file" {
				t.Fatal("ambient repository access exposed")
			}
		}
		return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"fixture","supported":true,"explanation":"independent source verification"}`}, nil
	})}
	w := DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: checkout}
	input := value.Map{"constraint": "No request-path lock"}
	first, err := w.Investigate(context.Background(), "verify", input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.Investigate(context.Background(), "verify", input)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || first["execution_evidence"] == "" || first["execution_evidence"] != second["execution_evidence"] {
		t.Fatal("lost independent receipt or repeated completed work", calls.Load(), first, second)
	}
	store, err := tasks.NewRepository(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.Read()
	if err != nil || len(value.Obj(m["entries"])) != 1 {
		t.Fatal(m, err)
	}
}
func TestSemanticMatcherFragmentsAreBoundedAndIncludeUnassignedDecisions(t *testing.T) {
	loc := storage.Locations{Home: t.TempDir()}
	s, err := decisions.New(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: config.Loader{Locations: loc}, Backend: leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		calls.Add(1)
		if len(r.Agent.Tools) != 0 {
			t.Fatal("semantic retrieval can collect unrelated source")
		}
		if len(r.Prompt) == 0 {
			t.Fatal("missing bounded assignment")
		}
		return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"matched_ids":["unassigned"]}`}, nil
	})}
	w := DecisionInvestigator{Base: base, Store: s, Locations: loc}
	docs := []decisions.ScopeDocument{}
	for i := 0; i < 12; i++ {
		docs = append(docs, decisions.ScopeDocument{ID: "unassigned", Text: string(rune('a'+i)) + strings.Repeat("source scope ", 500)})
	}
	ids, err := w.Match(context.Background(), "coordinator", docs)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "unassigned" || calls.Load() < 3 {
		t.Fatal(ids, calls.Load())
	}
}

func TestManagedDecisionSelectionIsRecheckedBeforeAcceptingResult(t *testing.T) {
	for _, relevant := range []bool{false, true} {
		t.Run(map[bool]string{false: "unrelated", true: "new-relevant"}[relevant], func(t *testing.T) {
			loc := storage.Locations{Home: t.TempDir()}
			dir := t.TempDir()
			ctx := context.Background()
			gitRun := func(args ...string) {
				if _, err := tasks.Git(ctx, dir, args...); err != nil {
					t.Fatal(err)
				}
			}
			gitRun("init")
			if err := os.WriteFile(filepath.Join(dir, "source.go"), []byte("source"), 0600); err != nil {
				t.Fatal(err)
			}
			gitRun("add", "source.go")
			store, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/1", dir)
			if err != nil {
				t.Fatal(err)
			}
			engine := Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
			runtime := Runtime{Engine: &engine, Locations: loc, Repository: "github.com/o/r", Directory: dir}
			s, err := runtime.decisionStore()
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Capture(ctx, decisions.Source{ID: "user", Kind: "user", Author: "user:1", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("preserve callback order"))
			if err != nil {
				t.Fatal(err)
			}
			definition := LeafDefinition{Store: store, Config: engine.Config, Repository: engine.Repository, Directory: dir, ReadOnly: true, Refresh: runtime.RefreshDecisionContext, Execution: func(Request) (value.Map, error) {
				return value.Map{"provider": "codex", "model": "fixture", "contract": "selection-test"}, nil
			}}
			worker := workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
				path := "elsewhere"
				if relevant {
					path = "source.go"
				}
				d := decisions.Decision{ID: "new", Revision: 1, Constraint: "Preserve callback order", Rationale: "Consumers observe completion before cleanup", UnsafeSimplification: "Swap callbacks", Consequence: "Consumers observe freed state", Scope: decisions.Scope{Statement: "Callback completion", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: path}}}}}, Status: "provisional", Sources: []string{"user"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
				if _, err := s.PutDecision(ctx, "", d); err != nil {
					t.Fatal(err)
				}
				text := `{"complete":true,"findings":[],"evidence":[]}`
				return Outcome{Complete: true, Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, Original: []byte(text), Evidence: "native-test", NativeReceipt: value.Map{"taskId": "native-test", "text": text, "cost": value.Map{"status": "completed"}}}, nil
			})
			managed := ManagedWorker{Store: store, Worker: worker, Spec: definition.Spec}
			request := Request{ID: "review", Role: "reviewer", Invocation: config.Invocation{Options: value.Map{}}, Inputs: value.Map{"paths": []any{"source.go"}}}
			_, err = managed.Execute(ctx, request)
			if relevant && err == nil {
				t.Fatal("new relevant decision accepted obsolete result")
			}
			if !relevant && err != nil {
				t.Fatal("unrelated catalog change invalidated work", err)
			}
			m, e := store.Read()
			if e != nil {
				t.Fatal(e)
			}
			for _, raw := range value.Obj(m["entries"]) {
				entry := value.Obj(raw)
				if relevant && entry["claim"] == nil {
					t.Fatal("lost recovery claim")
				}
				if !relevant && entry["claim"] != nil {
					t.Fatal("unrelated change retained unfinished claim")
				}
			}
		})
	}
}
