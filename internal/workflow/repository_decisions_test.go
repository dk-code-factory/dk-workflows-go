package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type decisionAPI func(context.Context, string, string, value.Map) (any, error)

func (f decisionAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	return f(ctx, method, path, body)
}

func TestDecisionWorkflowResumesRetainedPinBeforeLiveTip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init")
	git("branch", "-M", "main")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.test")
	file := filepath.Join(dir, "source.go")
	if err := os.WriteFile(file, []byte("original behavior"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "initial")
	old := git("rev-parse", "HEAD")
	engine := &Engine{Config: config.Loader{Locations: loc}}
	r := Runtime{Engine: engine, Locations: loc, Repository: "github.com/o/r", Directory: dir}
	s, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	tip := old
	r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch path {
		case "repos/o/r":
			return value.Map{"default_branch": "main"}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": tip}}, nil
		default:
			if strings.HasPrefix(path, "repos/o/r/pulls?state=all") {
				return []any{}, nil
			}
			return nil, fmt.Errorf("unexpected API %s %s", method, path)
		}
	})
	discovered := []string{}
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: engine.Config, Backend: leafBackend(func(_ context.Context, req agents.Request) (agents.Response, error) {
		m, err := value.Object([]byte(req.Prompt))
		if err != nil {
			return agents.Response{}, err
		}
		report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{}, "summary": "fixture"}
		switch value.String(m["role"]) {
		case "repository-decision-plan-areas":
			report["areas"] = []any{}
		case "repository-decision-discover":
			src := value.Obj(value.Obj(m["inputs"])["source"])
			discovered = append(discovered, value.String(src["commit"]))
			report["candidates"] = []any{}
			report["boundaries"] = []any{}
		default:
			return agents.Response{}, fmt.Errorf("unexpected role %v", m["role"])
		}
		data, err := json.Marshal(report)
		return agents.Response{Text: string(data)}, err
	})}
	r.DecisionWorker = &DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: dir, API: r.API}
	request := Request{ID: "bootstrap", Invocation: config.Invocation{Skill: config.RepoDecisions, Options: value.Map{"budget": 1}}}
	if _, err := r.decisions(ctx, request); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatal("expected budget stop", err)
	}
	if err := os.WriteFile(file, []byte("new behavior"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "advance default branch")
	tip = git("rev-parse", "HEAD")
	request.Invocation.Options = value.Map{"budget": 100}
	out, err := r.decisions(ctx, request)
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	c, err := s.Read("")
	if err != nil || !c.Coverage.Complete || c.Coverage.Commit != tip {
		t.Fatal(c.Coverage, err)
	}
	if !value.Equal(discovered, []string{old, tip}) {
		t.Fatal("did not finish old pin before catch-up", discovered)
	}
}

func TestContextAdmissionCountsArgumentsResponsesAndCancels(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	b := &DeliveryBudget{cancel: cancel}
	var calls atomic.Int32
	tool := b.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		calls.Add(1)
		return strings.Repeat("a", 7000), nil
	}})
	for ctx.Err() == nil {
		_, _ = tool.Execute(ctx, json.RawMessage(`{}`))
	}
	if calls.Load() > 8 || !errors.Is(context.Cause(ctx), errDeliveryContextExhausted) {
		t.Fatal("tool output bypassed cumulative limit or lost the cause", calls.Load(), context.Cause(ctx))
	}
	ctx2, cancel2 := context.WithCancelCause(context.Background())
	defer cancel2(nil)
	b2 := &DeliveryBudget{cancel: cancel2}
	tool = b2.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		t.Fatal("oversized arguments reached collector")
		return nil, nil
	}})
	if _, err := tool.Execute(ctx2, json.RawMessage(strings.Repeat("a", decisions.MaxContext))); !errors.Is(err, errDeliveryContextExhausted) ||
		!errors.Is(context.Cause(ctx2), errDeliveryContextExhausted) {
		t.Fatal("oversized input admitted or lost the cause", err, context.Cause(ctx2))
	}
	ctx3, cancel3 := context.WithCancelCause(context.Background())
	defer cancel3(nil)
	b3 := &DeliveryBudget{cancel: cancel3}
	tool = b3.Wrap(agents.Tool{Name: "proof", Execute: func(context.Context, json.RawMessage) (any, error) {
		return strings.Repeat("a", decisions.PageBytes), nil
	}})
	if result, err := tool.Execute(ctx3, json.RawMessage(`{}`)); result != nil || !errors.Is(err, errDeliveryPageTooLarge) ||
		!errors.Is(context.Cause(ctx3), errDeliveryPageTooLarge) {
		t.Fatal("oversized serialized response admitted or lost the cause", err, context.Cause(ctx3))
	}
}

func TestVerifyUsesExactStatementAndRetainsDeliveryFailure(t *testing.T) {
	t.Parallel()
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			const quote = "Keep the fixture marker unchanged."
			statement := quote + "\n" + strings.Repeat("Scoped rationale.\n", 200)
			original, err := value.Canonical(value.Map{"body": statement, "metadata": strings.Repeat("x", 16*1024)})
			if err != nil {
				t.Fatal(err)
			}
			source, err := store.Capture(ctx, decisions.Source{ID: "captured-pr", Kind: "maintainer",
				Author: "github:1", Endpoint: "repos/o/r/pulls/1", CheckedAt: "2026-12-11T12:00:00Z"}, original)
			if err != nil {
				t.Fatal(err)
			}
			const partial = "Reading the assigned proof."
			var native agents.Result
			worker := &SDKWorker{Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(ctx context.Context, request agents.Request) (agents.Response, error) {
					if !strings.Contains(request.Agent.Instructions, "Read assigned proof handles first with read_decision_proof using the exact captured source ID and offset 0") ||
						!strings.Contains(request.Agent.Instructions, "Follow next_offset until you have read the complete proof in the selected view") ||
						!strings.Contains(request.Agent.Instructions, "cite that same source ID and quote a relevant exact excerpt") ||
						!strings.Contains(request.Agent.Instructions, "offset 0 with raw=true only when the original GitHub object is material") {
						return agents.Response{}, fmt.Errorf("missing exact verification proof instructions")
					}
					var tool agents.Tool
					for _, offered := range request.Agent.Tools {
						if offered.Name == "read_decision_proof" {
							tool = offered
							break
						}
					}
					if tool.Execute == nil {
						return agents.Response{}, fmt.Errorf("missing read_decision_proof")
					}
					var read strings.Builder
					offset := 0
					for range 32 {
						parameters := value.Map{"id": source.ID, "offset": offset}
						if raw {
							parameters["raw"] = true
						}
						args, _ := value.Canonical(parameters)
						result, err := tool.Execute(ctx, args)
						if err != nil {
							if raw && errors.Is(err, errDeliveryContextExhausted) && result == nil {
								// The native transport may lose the tool refusal itself.
								return agents.Response{Text: partial}, ctx.Err()
							}
							return agents.Response{}, err
						}
						page := value.Obj(result)
						text, err := base64.StdEncoding.DecodeString(value.String(page["data"]))
						if err != nil {
							return agents.Response{}, err
						}
						if raw {
							if page["statement_sha256"] != nil || !strings.HasPrefix(string(original[offset:]), string(text)) || !value.Equal(page["source"], source) {
								return agents.Response{}, fmt.Errorf("explicit raw view did not return original bytes")
							}
							offset = value.Int(page["next_offset"])
							continue
						}
						if page["original_sha256"] != source.SHA256 || page["statement_sha256"] != value.Hash([]byte(statement)) || !value.Equal(page["source"], source) {
							return agents.Response{}, fmt.Errorf("statement detached from captured proof")
						}
						read.Write(text)
						offset = value.Int(page["next_offset"])
						if offset != 0 {
							continue
						}
						if read.String() != statement {
							return agents.Response{}, fmt.Errorf("statement was truncated")
						}
						report, err := value.Canonical(value.Map{"complete": true, "summary": "Checked the captured rationale.",
							"supported": true, "explanation": "The exact statement supports keeping the marker.",
							"sources": []string{source.ID}, "authority_source": source.ID, "authority_quote": quote})
						return agents.Response{Structured: report}, err
					}
					return agents.Response{}, fmt.Errorf("proof reading did not complete or stop within the limit")
				}),
				OnResult: func(_ Request, result agents.Result) error { native = result; return nil },
			}
			investigator := DecisionInvestigator{Base: worker, Store: store, Locations: loc, Directory: checkout}
			input := value.Map{"decision": value.Map{"id": "fixture-marker"}, "proof_handles": []string{source.ID}}
			report, err := investigator.Investigate(ctx, "verify", input)
			if !raw {
				if err != nil || report["complete"] != true || report["authority_source"] != source.ID || report["authority_quote"] != quote {
					t.Fatal("exact statement verification failed", report, err)
				}
				return
			}
			if !errors.Is(err, errDeliveryContextExhausted) || ctx.Err() != nil || report != nil ||
				native.Cost.Status != "cancelled" || native.Text != partial || native.TaskID == "" {
				t.Fatal("expected the failed child to retain its SDK receipt and controller cause", report, err, ctx.Err(), native)
			}
			repoTasks, err := tasks.NewRepository(loc, store.Repository, checkout)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := repoTasks.Read()
			if err != nil {
				t.Fatal(err)
			}
			key := tasks.Key(repoTasks.Subject, investigationID("verify", input), config.RepoDecisions, value.Map{})
			entry := value.Obj(value.Obj(manifest["entries"])[key])
			saved, err := repoTasks.Saved(entry)
			normalized := value.Obj(saved["normalized"])
			diagnostic := value.Obj(normalized["delivery_diagnostic"])
			nativeDiagnostic := value.Obj(value.Obj(saved["native_execution"])["diagnostic"])
			if err != nil || entry["claim"] != nil || saved["status"] != "failed" || normalized["complete"] != false ||
				nativeDiagnostic["code"] != "incomplete_invocation" ||
				!value.Equal(diagnostic, value.Map{"code": errDeliveryContextExhausted.code, "message": errDeliveryContextExhausted.message}) {
				t.Fatal("attempt did not retain both diagnostics", err, diagnostic, nativeDiagnostic)
			}
			receipt, err := storage.Read(filepath.Join(filepath.Dir(repoTasks.Root), "native-results", native.TaskID+".json"))
			rawResult, marshalErr := json.Marshal(native)
			want, parseErr := value.Object(rawResult)
			if err != nil || marshalErr != nil || parseErr != nil || !value.Equal(receipt["result"], want) {
				t.Fatal("diagnostic altered the immutable native receipt", err, marshalErr, parseErr)
			}
		})
	}
}

func TestVerificationProofKeepsLegacyAndStaleSourceAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	store, err := decisions.New(loc, "github.com/o/r", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const raw = `{"body":"Exact historical rationale","other":"Original metadata"}`
	const noBody = `{"body":null,"other":"Original metadata"}`
	for _, tc := range []struct {
		id, kind, endpoint, original, projected string
		stale                                   bool
	}{
		{id: "stale-github", kind: "maintainer", endpoint: "repos/O/R/pulls/3", original: raw, projected: "Exact historical rationale", stale: true},
		{id: "github-without-body", kind: "maintainer", endpoint: "repos/o/r/pulls/4", original: noBody, projected: noBody},
		{id: "other-repository", kind: "maintainer", endpoint: "repos/o/other/pulls/4", original: raw, projected: raw},
		{id: "local-code", kind: "code", original: raw, projected: raw},
		{id: "local-history", kind: "comment", original: raw, projected: raw},
	} {
		t.Run(tc.id, func(t *testing.T) {
			source, err := store.Capture(ctx, decisions.Source{ID: tc.id, Kind: tc.kind, Endpoint: tc.endpoint,
				Author: "github:1", CheckedAt: "2026-12-11T12:00:00Z", Stale: tc.stale}, []byte(tc.original))
			if err != nil {
				t.Fatal(err)
			}
			for _, route := range []struct{ verify, raw bool }{{false, false}, {true, false}, {true, true}} {
				collector := decisions.Evidence{Store: store}
				var available []agents.Tool
				if route.verify {
					available = evidenceTools(collector, true)
				} else {
					available = EvidenceTools(collector)
				}
				var tool agents.Tool
				for _, offered := range available {
					if offered.Name == "read_decision_proof" {
						tool = offered
						break
					}
				}
				if tool.Execute == nil {
					t.Fatal("missing read_decision_proof", route)
				}
				arguments := value.Map{"id": source.ID, "offset": 0}
				if route.raw {
					arguments["raw"] = true
				}
				args, err := value.Canonical(arguments)
				if err != nil {
					t.Fatal(err)
				}
				got, err := tool.Execute(ctx, args)
				page := value.Obj(got)
				want := tc.original
				if route.verify && !route.raw {
					want = tc.projected
				}
				text, decodeErr := base64.StdEncoding.DecodeString(value.String(page["data"]))
				if err != nil || decodeErr != nil || string(text) != want || !value.Equal(page["source"], source) {
					t.Fatal("incorrect proof bytes or source metadata", route, err, decodeErr)
				}
				if want != tc.original && (page["original_sha256"] != source.SHA256 || page["statement_sha256"] != value.Hash([]byte(want))) {
					t.Fatal("projected proof detached from the captured original", route)
				}
			}
		})
	}
}

func TestInvestigatorRoutesReconciliationAndMaintenanceProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	store, err := decisions.New(loc, "github.com/o/r", directory)
	if err != nil {
		t.Fatal(err)
	}
	const pr = "https://github.com/o/r/pull/1"
	const statement = "Keep the declared marker stable across code changes."
	const comment = "This applies to the synthetic test fixture."
	pull := value.Map{"number": 1, "html_url": pr, "title": "Fixture contract", "body": statement,
		"state": "open", "user": value.Map{"id": 42}, "fixture_metadata": strings.Repeat("x", 19*1024),
		"head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "o/r"}},
		"base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
	discussion := value.Map{"id": 101, "body": comment, "html_url": pr + "#issuecomment-101", "user": value.Map{"id": 42}}
	api := decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch {
		case path == "repos/o/r/pulls/1":
			return pull, nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "target"}}, nil
		case strings.HasPrefix(path, "repos/o/r/issues/1/comments?"):
			return []any{discussion}, nil
		case strings.Contains(path, "/reviews?") || strings.HasPrefix(path, "repos/o/r/pulls/1/comments?"):
			return []any{}, nil
		case path == "graphql":
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": "head", "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
		default:
			return nil, fmt.Errorf("unexpected fixture request %s %s", method, path)
		}
	})
	collector := decisions.Evidence{Store: store, API: api}
	index, err := collector.Pull(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := store.Read("")
	if err != nil {
		t.Fatal(err)
	}
	var pullSource decisions.Source
	for _, src := range catalog.Sources {
		if src.Endpoint == "repos/o/r/pulls/1" {
			pullSource = src
		}
	}
	const connectedCode = `{"body":"literal bytes in a pinned file"}`
	code, err := store.Capture(ctx, decisions.Source{ID: "connected-code", Kind: "code", Path: "fixture.json", Author: "git-blob", CheckedAt: "2026-12-11T12:00:00Z"}, []byte(connectedCode))
	if err != nil || pullSource.ID == "" {
		t.Fatal("missing captured input", err)
	}
	for _, phase := range []string{"reconcile", "maintenance"} {
		t.Run(phase, func(t *testing.T) {
			input := value.Map{"pr": pr, "source": index["source"]}
			if phase == "reconcile" {
				input = value.Map{"decision": value.Map{"id": "fixture-contract"}, "proof_handles": []string{pullSource.ID},
					"connected_candidates": []value.Map{{"id": "connected", "proofs": []string{code.ID}}}}
			}
			worker := &SDKWorker{Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(ctx context.Context, request agents.Request) (agents.Response, error) {
					payload, err := value.Object([]byte(request.Prompt))
					if err != nil {
						return agents.Response{}, err
					}
					assigned := value.Obj(payload["inputs"])
					var proof agents.Tool
					for _, tool := range request.Agent.Tools {
						if tool.Name == "read_decision_proof" {
							proof = tool
							break
						}
					}
					if proof.Execute == nil {
						return agents.Response{}, errors.New("missing investigator proof tool")
					}
					read := func(id string, raw bool) ([]byte, value.Map, error) {
						args := value.Map{"id": id, "offset": 0}
						if raw {
							args["raw"] = true
						}
						data, _ := value.Canonical(args)
						observation, err := proof.Execute(ctx, data)
						if err != nil {
							return nil, nil, err
						}
						page := value.Obj(observation)
						if page["next_offset"] != nil {
							return nil, page, errors.New("small assigned proof exceeded one page")
						}
						data, err = base64.StdEncoding.DecodeString(value.String(page["data"]))
						return data, page, err
					}
					var handles []string
					if phase == "maintenance" {
						if !strings.Contains(request.Agent.Instructions, `read_decision_proof({"id":"<inputs.source>","offset":0,"raw":true})`) {
							return agents.Response{}, errors.New("maintenance did not request the complete raw index")
						}
						id := value.String(assigned["source"])
						raw, rawPage, rawErr := read(id, true)
						projected, defaultPage, defaultErr := read(id, false)
						conversation, parseErr := value.Object(raw)
						indexed := value.List(conversation["source_index"])
						if rawErr != nil || defaultErr != nil || parseErr != nil || string(raw) != string(projected) ||
							defaultPage["statement_sha256"] != nil || rawPage["statement_sha256"] != nil || value.Hash(raw) != index["sha256"] ||
							conversation["complete"] != true || conversation["head"] != index["head"] ||
							conversation["pr"] != pr || len(indexed) != 2 || indexed[0] != pullSource.ID || conversation["threads"] == nil {
							return agents.Response{}, errors.New("maintenance lost raw conversation index or provenance")
						}
						handles = []string{pullSource.ID, value.String(indexed[1])}
					} else {
						primary := value.List(assigned["proof_handles"])
						connected := value.List(assigned["connected_candidates"])
						if len(primary) != 1 || len(connected) != 1 {
							return agents.Response{}, errors.New("reconciliation lost its assigned or connected proof")
						}
						related := value.List(value.Obj(connected[0])["proofs"])
						if len(related) != 1 {
							return agents.Response{}, errors.New("reconciliation lost its connected proof handle")
						}
						handles = []string{value.String(primary[0]), value.String(related[0])}
					}
					body, page, err := read(handles[0], false)
					if err != nil || string(body) != statement || page["original_sha256"] != pullSource.SHA256 || page["statement_sha256"] != value.Hash(body) {
						return agents.Response{}, fmt.Errorf("GitHub statement projection incomplete: %v", err)
					}
					body, page, err = read(handles[1], false)
					if phase == "maintenance" {
						if err != nil || string(body) != comment || page["statement_sha256"] != value.Hash(body) {
							return agents.Response{}, fmt.Errorf("indexed comment unavailable: %v", err)
						}
						return agents.Response{Structured: json.RawMessage(`{"complete":true,"summary":"Reviewed the conversation.","findings":[],"evidence":[],"candidates":[],"questions":[]}`)}, nil
					}
					if err != nil || string(body) != connectedCode || page["statement_sha256"] != nil || !value.Equal(page["source"], code) {
						return agents.Response{}, fmt.Errorf("connected exact code proof unavailable: %v", err)
					}
					return agents.Response{Structured: json.RawMessage(`{"complete":true,"summary":"Reconciled the connected scope.","questions":[]}`)}, nil
				}),
			}
			investigator := DecisionInvestigator{Base: worker, Store: store, Locations: loc, Directory: directory}
			report, err := investigator.Investigate(ctx, phase, input)
			if err != nil || report["complete"] != true || value.List(report["questions"]) == nil {
				t.Fatal("investigation proof route did not produce a valid phase report", phase, report, err)
			}
		})
	}
}

func TestDecisionInvocationPolicyAndAdmission(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	var calls atomic.Int32
	w := SDKWorker{BoundedContext: true, Provider: agents.Codex, Directory: t.TempDir(), Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls.Add(1)
		return agents.Response{}, nil
	})}
	for _, request := range []Request{
		{Role: "repository-decision-discover", Invocation: config.Invocation{Instructions: strings.Repeat("x", decisions.MaxContext), Options: value.Map{}}},
		{Role: "repository-decision-discover", Invocation: config.Invocation{Options: value.Map{}},
			nativeOutputSchema: value.Map{"type": "object", "description": strings.Repeat("x", decisions.MaxContext)}},
	} {
		if _, err := w.Execute(context.Background(), request); err == nil || calls.Load() != 0 {
			t.Fatal(err, calls.Load())
		}
	}
}
func TestDecisionInvestigatorRetainsClaudeStructuredPhaseOutput(t *testing.T) {
	t.Parallel()
	const raw = `{"complete":true,"summary":"Found one bounded area.","findings":[],"evidence":[],"areas":[{"id":"exact-area","revision":1,"name":"Exact area","description":"Bounded fixture behavior","includes":["Fixture behavior"],"commonly_confused_behavior":[],"anchors":["fixture.go"]}]}`
	for name, original := range map[string]string{
		"empty text":         "",
		"contradictory text": `{"complete":true,"summary":"No areas.","findings":[],"evidence":[],"areas":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			base := &SDKWorker{
				Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
					calls.Add(1)
					if !value.Equal(request.Agent.OutputSchema, investigationOutputSchema("plan-areas", nil)) {
						return agents.Response{}, fmt.Errorf("missing exact native schema")
					}
					for _, instruction := range []string{"native structured output schema", "top-level areas array", `"revision":1`, `"commonly_confused_behavior":[`, `decision_source({"offset":12,"path":"fixture.go"})`} {
						if !strings.Contains(request.Agent.Instructions, instruction) {
							return agents.Response{}, fmt.Errorf("missing plan-areas output instruction %q", instruction)
						}
					}
					return agents.Response{Text: original, Structured: json.RawMessage(raw)}, nil
				}),
			}
			input := value.Map{"intervals": []decisions.Interval{{Path: "fixture.go", Start: 12}}}
			investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
			report, err := investigator.Investigate(ctx, "plan-areas", input)
			if err != nil || len(value.List(report["areas"])) != 1 || !value.Text(report["execution_evidence"]) {
				t.Fatal("structured plan-areas receipt unavailable", report, err)
			}
			receiptPath := filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", value.String(report["execution_evidence"])+".json")
			receipt, err := storage.Read(receiptPath)
			native := value.Obj(receipt["result"])
			wantStructured, _ := value.Object([]byte(raw))
			if err != nil || native["text"] != original || !value.Equal(native["structured"], wantStructured) {
				t.Fatal("the receipt did not retain both native outputs", err)
			}
			investigator.Start.ReuseOnly = true
			reused, err := investigator.Investigate(ctx, "plan-areas", input)
			if err != nil || !value.Equal(reused["areas"], report["areas"]) || calls.Load() != 1 {
				t.Fatal("retained report was not revalidated and reused", reused, err, calls.Load())
			}

			repoTasks, err := tasks.NewRepository(loc, store.Repository, checkout)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := repoTasks.Read()
			if err != nil {
				t.Fatal(err)
			}
			assignment := investigationID("plan-areas", input)
			key := tasks.Key(repoTasks.Subject, assignment, config.RepoDecisions, value.Map{})
			entry := value.Obj(value.Obj(manifest["entries"])[key])
			components := value.Obj(entry["components"])
			pin := value.Obj(value.Obj(components["inputs"])["investigation"])
			captured, err := storage.Read(filepath.Join(repoTasks.Root, "inputs", value.String(pin["sha256"])+".json"))
			if err != nil || captured["output_schema"] != value.MustDigest(investigationOutputSchema("plan-areas", nil)) {
				t.Fatal("captured input lacks exact schema digest", err)
			}
			alteredInput := value.Merge(captured, value.Map{"output_schema": value.MustDigest(value.Map{"type": "object"})})
			alteredComponents := value.Merge(components, value.Map{"inputs": value.Map{
				"investigation": value.Map{"sha256": value.MustDigest(alteredInput)},
			}})
			alteredCapture := tasks.Capture{Key: key, Components: alteredComponents, Fingerprint: value.MustDigest(alteredComponents), Cacheable: true}
			if description := repoTasks.Describe(alteredCapture, entry); description["reason"] != "changed_inputs" || description["reusable"] != false {
				t.Fatal("changed output schema could reuse the original result", description)
			}
			for _, change := range []value.Map{{"text": original + " altered"}, {"structured": value.Map{"complete": false}}} {
				changed := value.Merge(receipt, value.Map{"result": value.Merge(native, change)})
				if err := storage.Write(receiptPath, changed); err != nil {
					t.Fatal(err)
				}
				if _, err := investigator.Investigate(ctx, "plan-areas", input); err == nil || !strings.Contains(err.Error(), "invalid retained native evidence") || calls.Load() != 1 {
					t.Fatal("altered native receipt was reused or replayed", err, calls.Load())
				}
			}
		})
	}
}

func TestClaudeStructuredInvestigationRejectsMissingInvalidOrOverlongResults(t *testing.T) {
	t.Parallel()
	const text = `{"complete":true,"summary":"No new decisions.","findings":[],"evidence":[],"candidates":[],"boundaries":[]}`
	const compact = `{"complete":true,"summary":"No new decisions.","candidates":[],"boundaries":[]}`
	const candidate = `{"id":"one","constraint":"Keep test deterministic.","rationale":"Fixture requirement.","unsafe_simplification":"Removing the guard.","consequence":"Test no longer detects the defect.","scope":{"statement":"Go test fixture","clauses":[{"paths":[{"kind":"file","path":"answer_test.go"}],"conditions":{"run":"unit"}}]},"sources":[]}`
	tests := []struct {
		name, output string
	}{
		{name: "missing structured output"},
		{name: "wrong condition type", output: strings.Replace(compact, `"candidates":[]`, `"candidates":[`+candidate+`]`, 1)},
		{name: "duplicate presentation arrays", output: text},
		{name: "missing boundaries", output: strings.Replace(compact, `,"boundaries":[]`, "", 1)},
		{name: "over budget", output: strings.Replace(compact, "No new decisions.", strings.Repeat("x", 8192), 1)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			var native agents.Result
			base := &SDKWorker{
				Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
					if !value.Equal(request.Agent.OutputSchema, investigationOutputSchema("discover", nil)) {
						return agents.Response{}, fmt.Errorf("missing exact discovery schema")
					}
					return agents.Response{Text: text, Structured: json.RawMessage(tc.output)}, nil
				}),
				OnResult: func(_ Request, result agents.Result) error { native = result; return nil },
			}
			investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
			report, err := investigator.Investigate(ctx, "discover", value.Map{})
			if err == nil || report != nil || native.TaskID == "" {
				t.Fatal("invalid structured result accepted or native task was not observed", report, err, native.TaskID)
			}
			path := filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", native.TaskID+".json")
			receipt, err := storage.Read(path)
			data, marshalErr := json.Marshal(native)
			retained, decodeErr := value.Object(data)
			if err != nil || marshalErr != nil || decodeErr != nil || !value.Equal(receipt["result"], retained) {
				t.Fatal("invalid or overlong native result receipt was not preserved", err, marshalErr, decodeErr)
			}
		})
	}
}

func TestClaudeDiscoveryRetainsDenseCandidatesAndBoundaries(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	store, err := decisions.New(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	// Match the size and record counts of the rejected live report without
	// copying live output into the test. Candidate and boundary bytes must all
	// survive the new transport.
	const proof = "captured-source"
	candidates := make([]any, 0, 5)
	for i := 0; i < 5; i++ {
		candidates = append(candidates, value.Map{
			"id": fmt.Sprintf("scope-%d", i), "constraint": strings.Repeat("c", 205),
			"rationale": strings.Repeat("r", 440), "unsafe_simplification": strings.Repeat("u", 172),
			"consequence": strings.Repeat("x", 210), "sources": []string{proof},
			"scope": value.Map{"statement": strings.Repeat("s", 76), "clauses": []value.Map{{
				"paths": []value.Map{{"kind": "file", "path": "answer_test.go"}}, "conditions": []string{"fixture test"},
			}}},
		})
	}
	boundaries := []any{
		value.Map{"kind": "boundary", "text": strings.Repeat("b", 450), "decisions": []string{"scope-0"}, "proofs": []string{proof}},
		value.Map{"kind": "contradiction", "text": strings.Repeat("q", 450), "decisions": []string{"scope-1"}, "proofs": []string{proof}},
	}
	original := value.Map{"complete": true, "summary": "Discovered five constraints and two questions.", "candidates": candidates, "boundaries": boundaries}
	raw, err := value.Canonical(original)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := value.Canonical(value.Merge(original, value.Map{"findings": []string{strings.Repeat("f", 1450)}, "evidence": []string{strings.Repeat("e", 190)}}))
	if err != nil || len(raw) < 7300 || len(raw) > decisions.PageBytes || len(legacy) <= decisions.PageBytes {
		t.Fatal("fixture does not exercise the measured transport overhead", len(raw), len(legacy), err)
	}
	var calls atomic.Int32
	base := &SDKWorker{
		Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(_ context.Context, req agents.Request) (agents.Response, error) {
			calls.Add(1)
			if strings.Contains(req.Agent.Instructions, "findings (array)") {
				return agents.Response{}, fmt.Errorf("generic presentation fields conflict with Claude discovery schema")
			}
			return agents.Response{Text: string(raw), Structured: json.RawMessage(raw)}, nil
		}),
	}
	investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
	input := value.Map{"source": value.Map{"id": proof}, "interval": decisions.Interval{ID: "fixture-interval"}}
	report, err := investigator.Investigate(ctx, "discover", input)
	want := value.Merge(original, value.Map{"findings": []any{}, "evidence": []any{}})
	receiptID := value.String(report["execution_evidence"])
	delete(report, "execution_evidence")
	if err != nil || receiptID == "" || !value.Equal(report, want) {
		t.Fatal("dense discovery lost candidate or boundary content", err, receiptID, len(raw))
	}
	receipt, err := storage.Read(filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", receiptID+".json"))
	native := value.Obj(receipt["result"])
	if err != nil || native["text"] != string(raw) || !value.Equal(native["structured"], original) {
		t.Fatal("normalized presentation fields changed the native receipt", err)
	}
	investigator.Start.ReuseOnly = true
	reused, err := investigator.Investigate(ctx, "discover", input)
	if err != nil || calls.Load() != 1 || !value.Equal(reused, value.Merge(want, value.Map{"execution_evidence": receiptID})) {
		t.Fatal("dense discovery was not reused from its original receipt", err, calls.Load())
	}
}

func TestCandidateDiscoveryChecksCatalogProofsBeforeRetainingComplete(t *testing.T) {
	t.Parallel()
	const absent = "No PR or statement evidence was found confirming that any test actively reads live-fixture.json; the constraint is conditional on active parsing."
	tests := []struct {
		name, field, citation, wantError string
		incomplete, duplicateLabel       bool
		unknownRef                       string
	}{
		{name: "prose counterevidence", field: "counterevidence", citation: absent, wantError: "structured output"},
		{name: "unknown counterevidence", field: "counterevidence", citation: "code-uncaptured", wantError: "counterevidence references an uncaptured source"},
		{name: "unknown history", field: "historical_sources", citation: "code-uncaptured", wantError: "historical evidence references an uncaptured source"},
		{name: "captured counterevidence", field: "counterevidence", citation: "code-captured"},
		{name: "captured history", field: "historical_sources", citation: "code-captured"},
		{name: "unknown decision reference", unknownRef: "unassigned-label", wantError: "unknown decision reference"},
		{name: "ambiguous decision reference", duplicateLabel: true, wantError: "ambiguous decision reference"},
		{name: "genuinely incomplete with a boundary", incomplete: true, wantError: "investigator incomplete"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Capture(ctx, decisions.Source{
				ID: "code-captured", Kind: "code", Author: "fixture", CheckedAt: "2026-12-20T00:00:00Z",
			}, []byte("A captured fixture proof."))
			if err != nil {
				t.Fatal(err)
			}
			// Go supplies the assigned primary proof when applying a proposal.
			// A well-formed but unknown primary here cannot become catalog evidence.
			candidate := value.Map{
				"id": "marker-version", "constraint": "Keep an integer marker version.",
				"rationale": "The fixture versions a schema.", "unsafe_simplification": "Change it to text.",
				"consequence": "Readers may reject the marker.", "sources": []string{"code-controller-installs-primary"},
				"scope": value.Map{"statement": "Marker metadata", "clauses": []value.Map{{
					"paths": []value.Map{{"kind": "file", "path": "live-fixture.json"}},
				}}},
			}
			if tc.field != "" {
				candidate[tc.field] = []string{tc.citation}
			}
			boundary := value.Map{
				"kind": "boundary", "text": "Which external reader interprets the marker?",
				"decisions": []string{"marker-version"}, "proofs": []string{"decision:marker-version"},
			}
			if tc.unknownRef != "" {
				boundary["decisions"] = []string{tc.unknownRef}
			}
			candidates := []any{candidate}
			if tc.duplicateLabel {
				candidates = append(candidates, value.Merge(candidate, value.Map{"constraint": "Keep the marker distinct from the answer."}))
			}
			payload := value.Map{
				"complete": !tc.incomplete, "summary": "Reviewed the selected marker.",
				"candidates": candidates, "boundaries": []any{boundary},
			}
			raw, err := value.Canonical(payload)
			if err != nil {
				t.Fatal(err)
			}
			var native agents.Result
			base := &SDKWorker{
				Provider: agents.Claude, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, req agents.Request) (agents.Response, error) {
					for _, phrase := range []string{"Completion covers the analysis of the assigned interval", "genuinely unresolved historical intent", "only exact captured source IDs"} {
						if !strings.Contains(req.Agent.Instructions, phrase) {
							return agents.Response{}, fmt.Errorf("missing discovery instruction %q", phrase)
						}
					}
					return agents.Response{Text: string(raw), Structured: json.RawMessage(raw)}, nil
				}),
				OnResult: func(_ Request, result agents.Result) error { native = result; return nil },
			}
			input := value.Map{"interval": decisions.Interval{ID: "fixture-interval"}}
			investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
			report, err := investigator.Investigate(ctx, "discover", input)
			if tc.wantError == "" {
				if err != nil || !value.Equal(report["candidates"], payload["candidates"]) || !value.Equal(report["boundaries"], payload["boundaries"]) {
					t.Fatal("captured evidence or wider boundary handle did not survive", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || report != nil || native.TaskID == "" {
				t.Fatal("invalid or incomplete proof report was accepted", report, err)
			}
			located, err := tasks.NewRepository(loc, store.Repository, checkout)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := located.Read()
			if err != nil {
				t.Fatal(err)
			}
			key := tasks.Key(located.Subject, investigationID("discover", input), config.RepoDecisions, value.Map{})
			entry := value.Obj(value.Obj(manifest["entries"])[key])
			retained, err := located.Saved(entry)
			if err != nil || retained["status"] == "complete" {
				t.Fatal("invalid or incomplete report was cached as complete", err)
			}
		})
	}
}

func TestCandidateReviewRetainsTypedQuestionsAndPhaseResults(t *testing.T) {
	t.Parallel()
	question := value.Map{
		"text": "Does this ordering apply to the other call path?",
		"kind": "boundary", "decisions": []string{"d-related"}, "proofs": []string{"code-exact", "area:ordering", "decision:d-related"},
	}
	tests := []struct {
		name, phase            string
		fields                 value.Map
		staleSupportingSources []string
		provider               agents.Provider
		wantError              string
	}{
		{name: "origins strings refused despite valid text", phase: "origins", fields: value.Map{
			"sources": []string{"code-exact"}, "questions": []string{"Does this ordering apply elsewhere?"},
		}, wantError: "structured output"},
		{name: "origins captured question", phase: "origins", fields: value.Map{
			"sources": []string{"code-exact"}, "counterevidence": []string{"code-other"}, "questions": []any{question},
		}},
		{name: "origins typo in a captured commit citation", phase: "origins", fields: value.Map{
			"sources": []string{"code-exact", "commit-22e942e3ad42c5c4e60aabd9b"}, "questions": []any{question},
		}, wantError: `uncaptured source "commit-22e942e3ad42c5c4e60aabd9b" in sources`},
		{name: "verify refuses uncaptured authority", phase: "verify", fields: value.Map{
			"supported": true, "explanation": "Checked current scope.", "authority_source": "area:ordering",
			"authority_quote": "Preserve ordering here.",
		}, wantError: `uncaptured source "area:ordering" in authority_source`},
		{name: "reconcile refuses uncaptured counterevidence", phase: "reconcile", fields: value.Map{
			"counterevidence": []string{"commit-uncaptured"},
		}, wantError: `uncaptured source "commit-uncaptured" in counterevidence`},
		{name: "reconcile refuses uncaptured supersession source", phase: "reconcile", fields: value.Map{
			"supersedes": []string{"d-earlier"}, "supersession_source": "missing-pr", "supersession_quote": "Replace the earlier choice.",
		}, wantError: `uncaptured source "missing-pr" in supersession_source`},
		{name: "verification retains a negative verdict", phase: "verify", fields: value.Map{
			"supported": false, "explanation": "Current code does not support the constraint.", "questions": []any{question},
		}},
		{name: "verification retains exact authority", phase: "verify", staleSupportingSources: []string{"pr-stale"}, fields: value.Map{
			"supported": true, "explanation": "The retained statement covers the constraint.",
			"authority_source": "pr-exact", "authority_quote": "Preserve ordering here.",
			"sources": []string{"pr-exact"}, "replaced_sources": []string{"pr-stale"},
		}},
		{name: "Claude refuses any replacement on an empty list", phase: "verify", fields: value.Map{
			"supported": true, "explanation": "Another proof suffices.", "replaced_sources": []string{"blob-current"},
		}, wantError: "structured output"},
		{name: "Claude refuses replacement outside its enum", phase: "verify", staleSupportingSources: []string{"pr-stale"}, fields: value.Map{
			"supported": true, "explanation": "Another proof suffices.", "replaced_sources": []string{"blob-current"},
		}, wantError: "structured output"},
		{name: "Codex refuses unassigned replacement before reuse", phase: "verify", provider: agents.Codex, fields: value.Map{
			"supported": true, "explanation": "Another proof suffices.", "replaced_sources": []string{"blob-current"},
		}, wantError: "not an assigned stale supporting source"},
		{name: "Codex refuses question key instead of text before reuse", phase: "verify", provider: agents.Codex, fields: value.Map{
			"supported": true, "explanation": "The assigned code supports ordering.",
			"questions": []any{value.Map{"question": "Was the ordering intentional?", "kind": "intent", "proofs": []string{"code-exact"}}},
		}, wantError: "investigation question requires nonempty text"},
		{name: "Codex preserves legacy origins question without kind", phase: "origins", provider: agents.Codex, fields: value.Map{
			"sources": []string{"code-exact"}, "questions": []any{value.Map{"text": "Which ordering is required?"}},
		}},
		{name: "Codex refuses unknown reconciliation question kind", phase: "reconcile", provider: agents.Codex, fields: value.Map{
			"questions": []any{value.Merge(question, value.Map{"kind": "unknown"})},
		}, wantError: "unknown investigation question kind"},
		{name: "reconciliation retains replacement", phase: "reconcile", fields: value.Map{
			"supersedes": []string{"d-earlier"}, "supersession_source": "pr-exact",
			"supersession_quote": "This scoped decision replaces the earlier choice.", "questions": []any{question},
		}},
		{name: "origins permits absent questions", phase: "origins", fields: value.Map{"sources": []string{}}},
		{name: "reconciliation permits absent questions", phase: "reconcile"},
		{name: "absence of authority leaves reconciliation provisional", phase: "reconcile", fields: value.Map{
			"sources": []string{"code-exact"}, "questions": []any{question},
		}},
		{name: "inaccessible required origins evidence stays incomplete", phase: "origins", fields: value.Map{
			"complete": false, "sources": []string{}, "questions": []any{question},
		}, wantError: "investigator incomplete"},
		{name: "unfinished reconciliation page stays incomplete", phase: "reconcile", fields: value.Map{
			"complete": false, "questions": []any{question},
		}, wantError: "investigator incomplete"},
		{name: "blocked verification has no implied verdict", phase: "verify",
			fields: value.Map{"complete": false}, wantError: "investigator incomplete"},
		{name: "missing required verification proof blocks despite partial support", phase: "verify",
			fields: value.Map{"complete": false, "supported": true, "explanation": "A required current source could not be inspected."}, wantError: "investigator incomplete"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"code-exact", "code-other", "pr-exact", "pr-stale", "commit-22e942e3ad42c5c4e60aabd9"} {
				if _, err := store.Capture(ctx, decisions.Source{ID: id, Kind: "comment", Author: "github:42",
					CheckedAt: "2026-12-11T12:00:00Z", Stale: id == "pr-stale"}, []byte("Captured fixture proof: "+id)); err != nil {
					t.Fatal(err)
				}
			}
			catalog, err := store.Read("")
			if err != nil {
				t.Fatal(err)
			}
			payload := value.Merge(value.Map{"complete": true, "summary": "Observed the selected evidence."}, tc.fields)
			structured, err := value.Canonical(payload)
			if err != nil {
				t.Fatal(err)
			}
			text, err := value.Canonical(value.Map{
				"complete": true, "summary": "The ordinary text contains valid questions.",
				"sources": []string{"code-exact"}, "questions": []any{question}, "findings": []any{}, "evidence": []any{},
			})
			if err != nil {
				t.Fatal(err)
			}
			provider := tc.provider
			if provider == "" {
				provider = agents.Claude
			}
			var schema value.Map
			if provider == agents.Claude {
				schema = investigationOutputSchema(tc.phase, tc.staleSupportingSources)
			} else {
				text, err = value.Canonical(value.Merge(payload, value.Map{"findings": []any{}, "evidence": []any{}}))
				if err != nil {
					t.Fatal(err)
				}
				structured = nil
			}
			var calls atomic.Int32
			var native agents.Result
			base := &SDKWorker{
				Provider: provider, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
					calls.Add(1)
					if !value.Equal(request.Agent.OutputSchema, schema) {
						return agents.Response{}, fmt.Errorf("wrong schema for %s", tc.phase)
					}
					var required []string
					switch tc.phase {
					case "origins":
						required = []string{"Completion covers the assigned origins search"}
					case "reconcile":
						required = []string{"Completion covers the assigned connected candidate page", "controller assigns later pages separately"}
					}
					if len(required) != 0 {
						required = append(required, "completed inspection may find no authoritative source", "unproven intent provisional",
							"material unresolved questions as typed objects", "Set complete=false if required evidence is inaccessible", "material report is unfinished")
					}
					required = append(required, "two supported claims that cannot both hold for the same subject and applicable scope",
						"Different labels for compatible roles can both be correct", "kind=intent for unresolved historical rationale",
						"kind=boundary for uncertain applicability", "Copy every character verbatim")
					if provider == agents.Codex {
						required = append(required, "exact question keys text", "kind (intent, boundary or contradiction)",
							"decisions (array of related decision IDs) and proofs (array of exact proof handles)")
					}
					for _, phrase := range required {
						if !strings.Contains(request.Agent.Instructions, phrase) {
							return agents.Response{}, fmt.Errorf("missing %s instruction %q", tc.phase, phrase)
						}
					}
					return agents.Response{Text: string(text), Structured: json.RawMessage(structured)}, nil
				}),
				OnResult: func(_ Request, result agents.Result) error { native = result; return nil },
			}
			investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
			input := value.Map{"decision": value.Map{"id": "d-pinned"}}
			if tc.phase == "verify" {
				input["stale_supporting_sources"] = append([]string{}, tc.staleSupportingSources...)
			}
			report, err := investigator.Investigate(ctx, tc.phase, input)
			if native.TaskID == "" {
				t.Fatal("native result was not recorded", err)
			}
			path := filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", native.TaskID+".json")
			receiptBytes, readErr := os.ReadFile(path)
			receipt, decodeErr := value.Object(receiptBytes)
			if readErr != nil || decodeErr != nil || value.Obj(receipt["result"])["text"] != string(text) {
				t.Fatal("original text changed in the receipts", readErr, decodeErr)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || report != nil {
					t.Fatal("malformed or blocked result was accepted", report, err)
				}
				if strings.Contains(tc.wantError, "uncaptured source") || strings.Contains(tc.wantError, "investigation question") {
					original := structured
					if provider == agents.Codex {
						original = text
					}
					checkRejectedInvestigationReport(t, store, catalog, loc, checkout, tc.phase, input, original, receipt)
				}
				investigator.Start.ReuseOnly = true
				if reused, err := investigator.Investigate(ctx, tc.phase, input); err == nil || reused != nil || calls.Load() != 1 {
					t.Fatal("invalid or incomplete report was retained as reusable completion", reused, err, calls.Load())
				}
				retainedBytes, err := os.ReadFile(path)
				if err != nil || string(retainedBytes) != string(receiptBytes) {
					t.Fatal("reuse check changed the immutable SDK receipt", err)
				}
				return
			}
			want := value.Merge(payload, value.Map{
				"findings": []any{}, "evidence": []any{}, "execution_evidence": native.TaskID,
			})
			if _, ok := want["questions"]; !ok && provider == agents.Claude {
				want["questions"] = []any{}
			}
			var wantStructured any
			if provider == agents.Claude {
				wantStructured = payload
			}
			if err != nil || !value.Equal(report, want) || !value.Equal(value.Obj(receipt["result"])["structured"], wantStructured) {
				t.Fatal("phase receipt or material fields changed", report, err)
			}
			investigator.Start.ReuseOnly = true
			reused, err := investigator.Investigate(ctx, tc.phase, input)
			if err != nil || calls.Load() != 1 || !value.Equal(reused, want) {
				t.Fatal("retained report differs on reuse", reused, err, calls.Load())
			}
		})
	}
}

func checkRejectedInvestigationReport(t *testing.T, store *decisions.Store, before decisions.Catalog, loc storage.Locations, checkout, phase string, input value.Map, original []byte, receipt value.Map) {
	t.Helper()
	after, err := store.Read("")
	if err != nil || decisions.Snapshot(after) != decisions.Snapshot(before) {
		t.Fatal("invalid report changed the decision catalog", err)
	}
	repoTasks, err := tasks.NewRepository(loc, store.Repository, checkout)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := repoTasks.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := tasks.Key(repoTasks.Subject, investigationID(phase, input), config.RepoDecisions, value.Map{})
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	saved, err := repoTasks.Saved(entry)
	if err != nil || entry["claim"] != nil || saved["status"] != "failed" || value.Obj(saved["normalized"])["complete"] != false {
		t.Fatal("invalid report became complete rather than retaining a failed attempt", err, saved["status"])
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
	result := value.Obj(receipt["result"])
	if err != nil || string(raw) != string(original) || value.Obj(result["cost"])["status"] != "completed" {
		t.Fatal("validation altered the returned original or the SDK receipt", err)
	}
}

func TestDecisionInvestigatorRetainsBoundaryReport(t *testing.T) {
	t.Parallel()
	const raw = `{"complete":true,"summary":"Inspected the applicable call path.","findings":[],"evidence":[],"settled":true,"explanation":"The pinned test covers this branch.","sources":["code-proof"]}`
	const unresolved = `{"complete":true,"summary":"Inspected the available proof.","findings":[],"evidence":[],"settled":false,"explanation":"The current code shows ordering, but the available proof does not establish historical intent.","sources":["code-proof"]}`
	const structured = `{"complete":true,"summary":"Inspected the applicable call path.","settled":true,"explanation":"The pinned test covers this branch.","sources":["code-proof"]}`
	const prefix = "I finished checking the assigned boundary and its exact proof.\n\n"
	for _, tc := range []struct {
		name, text, output, wantError, explanation string
		claude, settled                            bool
	}{
		{name: "prefaced settlement", text: prefix + "```json\n" + raw + "\n```", settled: true},
		{name: "prefaced unresolved", text: prefix + strings.Replace(raw, `"settled":true`, `"settled":false`, 1)},
		{name: "Codex completes inspection without settling intent", text: unresolved,
			explanation: "The current code shows ordering, but the available proof does not establish historical intent."},
		{name: "Codex unfinished inspection cannot settle", text: strings.Replace(unresolved, `"complete":true`, `"complete":false`, 1),
			wantError: "investigator incomplete"},
		{name: "incomplete", text: prefix + strings.Replace(raw, `"complete":true`, `"complete":false`, 1), wantError: "investigator incomplete"},
		{name: "nonboolean completion", text: prefix + strings.Replace(raw, `"complete":true`, `"complete":"true"`, 1), wantError: "explicit completion"},
		{name: "nonboolean verdict", text: prefix + strings.Replace(raw, `"settled":true`, `"settled":"true"`, 1), wantError: "settled boolean"},
		{name: "missing explanation", text: prefix + strings.Replace(raw, `"explanation":"The pinned test covers this branch.",`, "", 1), wantError: "nonempty explanation"},
		{name: "missing sources", text: prefix + strings.Replace(raw, `,"sources":["code-proof"]`, "", 1), wantError: "sources array"},
		{name: "nonstring source", text: prefix + strings.Replace(raw, `["code-proof"]`, `[false]`, 1), wantError: "nonempty strings"},
		{name: "multiple objects", text: prefix + raw + "\n" + raw, wantError: "structured report"},
		{name: "Claude settlement ignores nonreport text", claude: true, text: "Proof commentary\n\n```yaml\nproof: first\n```\n\n" + raw, output: structured, settled: true},
		{name: "Claude unresolved ignores contradictory text", claude: true, text: raw, output: strings.Replace(structured, `"settled":true`, `"settled":false`, 1)},
		{name: "Claude incomplete despite valid text", claude: true, text: raw, output: `{"complete":false,"summary":"The required proof is unavailable."}`, wantError: "investigator incomplete"},
		{name: "Claude missing structured result", claude: true, text: raw, wantError: "structured output"},
		{name: "Claude structured result is not an object", claude: true, text: raw, output: `[]`, wantError: "structured output"},
		{name: "Claude malformed structured verdict", claude: true, text: raw, output: strings.Replace(structured, `"settled":true`, `"settled":"true"`, 1), wantError: "structured output"},
		{name: "Claude missing structured verdict", claude: true, text: raw, output: strings.Replace(structured, `"settled":true,`, "", 1), wantError: "settled boolean"},
		{name: "Claude missing structured explanation", claude: true, text: raw, output: strings.Replace(structured, `"explanation":"The pinned test covers this branch.",`, "", 1), wantError: "nonempty explanation"},
		{name: "Claude missing structured sources", claude: true, text: raw, output: strings.Replace(structured, `,"sources":["code-proof"]`, "", 1), wantError: "sources array"},
		{name: "Claude refuses area locator in sources", claude: true, text: raw, output: strings.Replace(structured, `"code-proof"`, `"area:fixture"`, 1), wantError: `uncaptured source "area:fixture" in sources`},
		{name: "Codex refuses unknown declared source", text: strings.Replace(raw, `"code-proof"`, `"missing-proof"`, 1), wantError: `uncaptured source "missing-proof" in sources`},
		{name: "Claude oversize structured result", claude: true, text: raw, output: strings.Replace(structured, "Inspected the applicable call path.", strings.Repeat("x", decisions.PageBytes), 1), wantError: "output exceeds reserved 8 KB"},
		{name: "Claude oversize raw text", claude: true, text: strings.Repeat("x", decisions.PageBytes+1), output: structured, wantError: "output exceeds reserved 8 KB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			store, err := decisions.New(loc, "github.com/o/r", checkout)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Capture(ctx, decisions.Source{ID: "code-proof", Kind: "code", Author: "git-blob",
				CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Pinned boundary proof")); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			var native agents.Result
			provider := agents.Codex
			var schema value.Map
			if tc.claude {
				provider = agents.Claude
				schema = boundaryInvestigationOutputSchema()
			}
			base := &SDKWorker{
				Provider: provider, Model: "fixture-model", Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
					calls.Add(1)
					if !value.Equal(request.Agent.OutputSchema, schema) {
						return agents.Response{}, fmt.Errorf("unexpected boundary output schema for %s", provider)
					}
					const blocker = "Set complete=false when the assigned investigation is unfinished or required proof is inaccessible."
					required := []string{blocker, "An inspected question can remain unsettled."}
					if !tc.claude {
						required = []string{blocker, "set complete=true even if available evidence leaves historical intent or scope unresolved",
							"set settled=false and describe the unresolved gap in explanation"}
					}
					for _, phrase := range required {
						if !strings.Contains(request.Agent.Instructions, phrase) {
							return agents.Response{}, fmt.Errorf("missing %s boundary instruction %q", provider, phrase)
						}
					}
					return agents.Response{Text: tc.text, Structured: json.RawMessage(tc.output)}, nil
				}),
				OnResult: func(_ Request, result agents.Result) error { native = result; return nil },
			}
			investigator := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout}
			input := value.Map{"question": decisions.Question{ID: "q-boundary", Kind: "boundary", Text: "Does this apply to the other call path?", Proofs: []string{"code-proof", "area:fixture"}}}
			report, err := investigator.Investigate(ctx, "boundary", input)
			path := filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", native.TaskID+".json")
			original, readErr := os.ReadFile(path)
			receipt, decodeErr := value.Object(original)
			if readErr != nil || decodeErr != nil || value.Obj(receipt["result"])["text"] != tc.text {
				t.Fatal("SDK receipt lost the original boundary report", readErr, decodeErr)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || report != nil {
					t.Fatal("malformed or incomplete boundary report was accepted", report, err)
				}
				investigator.Start.ReuseOnly = true
				if reused, err := investigator.Investigate(ctx, "boundary", input); err == nil || reused != nil || calls.Load() != 1 {
					t.Fatal("invalid boundary work became reusable", reused, err, calls.Load())
				}
				return
			}
			explanation := tc.explanation
			if explanation == "" {
				explanation = "The pinned test covers this branch."
			}
			if err != nil || report["complete"] != true || report["settled"] != tc.settled || report["execution_evidence"] != native.TaskID ||
				report["explanation"] != explanation || !value.Equal(report["sources"], []string{"code-proof"}) {
				t.Fatal("boundary report did not retain the exact verdict and proof", report, err)
			}
			if tc.claude {
				exact, err := value.Object([]byte(tc.output))
				if err != nil || !value.Equal(value.Obj(receipt["result"])["structured"], exact) {
					t.Fatal("SDK receipt differs from the original structured boundary output", err)
				}
			}
			investigator.Start.ReuseOnly = true
			reused, err := investigator.Investigate(ctx, "boundary", input)
			after, readErr := os.ReadFile(path)
			if err != nil || readErr != nil || string(after) != string(original) || calls.Load() != 1 || !value.Equal(reused, report) {
				t.Fatal("retained boundary report was not revalidated from the original receipt", reused, err, readErr, calls.Load())
			}
		})
	}
}

func TestInvestigationDistinguishesConstraintFromChangingIt(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"discover", "maintenance", "origins", "verify", "reconcile", "boundary"} {
		for _, structured := range []bool{false, true} {
			instructions := investigationResponseInstructions(phase, structured)
			for _, phrase := range []string{
				"constraint is the behavior the decision actually requires within its scope",
				"unsafe_simplification is a contemplated change",
				"consequence describes what would happen if that change were made",
				"affirmative evidence for two incompatible claims about the same subject under the same conditions",
			} {
				if !strings.Contains(instructions, phrase) {
					t.Errorf("%s (structured=%t) lacks %q", phase, structured, phrase)
				}
			}
		}
	}
}

func TestBoundaryInvestigationPreservesLegacyReportFields(t *testing.T) {
	t.Parallel()
	const raw = `{"complete":true,"settled":false,"findings":[],"evidence":[]}`
	for _, text := range []string{raw, "```json\n" + raw + "\n```"} {
		want, originalErr := parseReport(text)
		got, err := decodeInvestigationReport(text, "boundary")
		if originalErr != nil || err != nil || !value.Equal(got, want) || validateInvestigationReport(nil, "boundary", nil, got) != nil {
			t.Fatal("canonical or fenced boundary report changed", got, originalErr, err)
		}
	}
	wrong := strings.Replace(raw, `"settled":false`, `"settled":"false"`, 1)
	if report, err := decodeInvestigationReport(wrong, "boundary"); err != nil || validateInvestigationReport(nil, "boundary", nil, report) == nil {
		t.Fatal("legacy boundary report bypassed the settled verdict check", report, err)
	}
}

func TestInvestigationPrefaceDoesNotChangeTheReportContract(t *testing.T) {
	t.Parallel()
	const raw = `{"complete":true,"summary":"No new maintenance decisions.","findings":[],"evidence":[],"candidates":[],"questions":[]}`
	const prefix = "The source_id identifies the complete scoped evidence.\n\n"
	const fence = "```json\n" + raw + "\n```"
	for _, text := range []string{raw, fence, prefix + raw, prefix + fence} {
		report, err := decodeInvestigationReport(text, "maintenance")
		if err != nil || report["summary"] != "No new maintenance decisions." {
			t.Fatal("valid original report unavailable", report, err)
		}
	}
	for _, text := range []string{
		prefix + raw + raw, prefix + fence + "\n\n" + raw, prefix + raw + "\nTrailing prose.",
		"Here is another object {}.\n\n" + raw, "fmt.Println(\"unrelated\");\n\n" + raw,
		strings.Repeat("Long ", 80) + ".\n\n" + raw,
		prefix + strings.Replace(raw, `"questions":[]`, `"questions":false`, 1),
		prefix + strings.Replace(raw, `,"questions":[]`, "", 1),
		prefix + strings.Replace(raw, `"summary":"No new maintenance decisions."`, `"summary":true`, 1),
		prefix + strings.Replace(raw, `"complete":true`, `"complete":"true"`, 1),
	} {
		if _, err := decodeInvestigationReport(text, "maintenance"); err == nil {
			t.Fatal("ambiguous or malformed investigator report accepted", text)
		}
	}
	for _, malformed := range []string{
		strings.Replace(raw, `"questions":[]`, `"questions":false`, 1),
		strings.Replace(raw, `,"questions":[]`, "", 1),
		strings.Replace(raw, `"summary":"No new maintenance decisions."`, `"summary":true`, 1),
		strings.Replace(raw, `"summary":"No new maintenance decisions.",`, "", 1),
	} {
		for _, text := range []string{malformed, "```json\n" + malformed + "\n```"} {
			if _, err := decodeInvestigationReport(text, "maintenance"); err == nil {
				t.Fatal("exact framing bypassed required maintenance fields", text)
			}
		}
	}
	if _, err := DecodeReport(prefix + raw); err == nil {
		t.Fatal("ordinary reviewer report boundary accepted an investigator preface")
	}
	if _, err := decodeInvestigationReport(raw, "discover"); err == nil {
		t.Fatal("discovery bypassed its required boundaries array")
	}
	if _, err := decodeInvestigationReport(prefix+strings.Replace(raw, `"questions":[]`, `"boundaries":[]`, 1), "discover"); err != nil {
		t.Fatal("single compact discovery response was rejected", err)
	}
	for _, area := range []string{`null`, `{"revision":"1"}`, `{"commonly_confused_behavior":"not an array"}`, `{"revision":false}`} {
		report, err := decodeInvestigationReport(prefix+`{"complete":true,"summary":"Area test.","findings":[],"evidence":[],"areas":[`+area+`]}`, "plan-areas")
		if err != nil || validateInvestigationReport(nil, "plan-areas", nil, report) == nil {
			t.Fatal("incorrect area fields passed the phase validator", area, err)
		}
	}
}

func TestDecisionInvestigatorIsolationReceiptsAndReuse(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "AGENTS.md"), []byte("ambient instructions must not load"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := decisions.New(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: loc}
	admission := config.Admission{ID: "investigator-selection", Scope: "github.com/o/r", Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"version": 1, "repository": "github.com/o/r", "policy": value.Map{"mode": "custom", "include": []any{"AGENTS.md"}, "exclude": []any{}}}, Request: "Use repository guidance for repository work", Source: "user:original", Quote: "Use repository guidance"}
	if _, err := loader.Admit(ctx, admission); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Backend: leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		calls.Add(1)
		if strings.Contains(r.Prompt, "ambient instructions must not load") {
			return agents.Response{}, fmt.Errorf("investigator adopted ambient repository guidance")
		}
		payload, err := value.Object([]byte(r.Prompt))
		if err != nil || payload["role"] != "repository-decision-verify" {
			return agents.Response{}, fmt.Errorf("investigator lost its phase role: %v: %v", payload, err)
		}
		if r.Agent.Directory == checkout || !strings.HasPrefix(r.Agent.Directory, s.Root) {
			return agents.Response{}, fmt.Errorf("repository ambient guidance can bypass broker: %s", r.Agent.Directory)
		}
		thread := value.Obj(r.Agent.Native["thread"])
		if thread["sandbox"] != "read-only" || thread["approvalPolicy"] != "never" {
			return agents.Response{}, fmt.Errorf("investigator lost native read-only/approval restrictions: %v", thread)
		}
		for _, name := range []string{"features.shell_tool", "features.unified_exec", "features.js_repl", "features.code_mode", "features.multi_agent", "features.multi_agent_v2"} {
			if value.Obj(thread["config"])[name] != false {
				return agents.Response{}, fmt.Errorf("investigator native executable capability exposed: %s", name)
			}
		}
		// Verify the complete read-only broker surface, including the new evidence
		// readers. Return errors from this SDK goroutine; t.Fatal uses Goexit and
		// would leave the SDK waiting for a terminal receipt that cannot arrive.
		wanted := map[string]bool{}
		for _, name := range []string{"read_decision_proof", "decision_git_history", "decision_source", "decision_pull_evidence", "decision_commit_pulls", "decision_find_statements", "read_decision_statement", "search_decisions", "get_decision", "resolve_decision_context", "search_knowledge", "get_knowledge", "resolve_knowledge_context"} {
			wanted[name] = true
		}
		if len(r.Agent.Tools) != len(wanted) {
			return agents.Response{}, fmt.Errorf("expected only evidence and decision tools, got %d", len(r.Agent.Tools))
		}
		for _, tool := range r.Agent.Tools {
			if !wanted[tool.Name] {
				return agents.Response{}, fmt.Errorf("unexpected or duplicate investigator tool: %s", tool.Name)
			}
			delete(wanted, tool.Name)
		}
		return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"fixture","supported":true,"explanation":"independent source verification"}`}, nil
	})}
	w := DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: checkout}
	input := value.Map{"constraint": "No request-path lock"}
	first, err := w.Investigate(ctx, "verify", input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.Investigate(ctx, "verify", input)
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
	t.Parallel()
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
	t.Parallel()
	for _, relevant := range []bool{false, true} {
		t.Run(map[bool]string{false: "unrelated", true: "new-relevant"}[relevant], func(t *testing.T) {
			t.Parallel()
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
				if !value.Text(value.Obj(r.Inputs["repository_decisions"])["selection_fingerprint"]) {
					t.Fatal("initial managed decision enrichment never reached the worker", r.Inputs)
				}
				path := "elsewhere"
				if relevant {
					path = "source.go"
				}
				d := decisions.Decision{ID: "new", Revision: 1, Constraint: "Preserve callback order", Rationale: "Consumers observe completion before cleanup", UnsafeSimplification: "Swap callbacks", Consequence: "Consumers observe freed state", Scope: decisions.Scope{Statement: "Callback completion", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: path}}}}}, Status: "provisional", Sources: []string{"user"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
				if _, err := s.PutDecision(ctx, "", d); err != nil {
					t.Fatal(err)
				}
				text := `{"complete":true,"findings":[],"evidence":[]}`
				return recordManagedFixture(t, store, r, Outcome{Complete: true, Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, Original: []byte(text), Evidence: "native-test", NativeReceipt: value.Map{"taskId": "native-test", "text": text, "cost": value.Map{"status": "completed"}}}), nil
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

func TestAutomaticDecisionScopeIncludesUntrackedSourcesAndRefreshes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir(), Env: func(string) string { return "" }}
	gitRun := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	gitRun("init")
	gitRun("config", "user.name", "Fixture")
	gitRun("config", "user.email", "fixture@example.test")
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "initial")
	write(".gitignore", "ignored/\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "initial")
	base := gitRun("rev-parse", "HEAD")
	write("README.md", "tracked edit")
	write("ignored/generated.go", "ignored")
	runtime := Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}}, Locations: loc, Repository: "github.com/o/r", Directory: dir}
	s, err := runtime.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:1", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Preserve source callback order")); err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "source", Revision: 1, Constraint: "Preserve source callback order", Rationale: "Consumers observe completion", UnsafeSimplification: "Swap callbacks", Consequence: "Consumers observe freed state", Scope: decisions.Scope{Statement: "Source files", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "directory", Path: "src"}}}}}, Status: "provisional", Sources: []string{"proof"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
	if _, err = s.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(ctx, "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil }); err != nil {
		t.Fatal(err)
	}
	req := Request{Role: "reviewer", Inputs: value.Map{"base": base}}
	before, err := runtime.selectDecisionContext(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !before.hasControllerEvidence("repository_decisions") {
		t.Fatal("selected repository decisions lost private provenance")
	}
	validation := before
	validation.Inputs = value.Merge(before.Inputs, value.Map{"operation": "registered-controller-selection"})
	selectedInputs := []string{"operation"}
	validation.Binding = &StageBinding{Inputs: &selectedInputs}
	if _, err := validationControllerRequest(validation); err != nil {
		t.Fatal("genuine scoped decision projection rejected", err)
	}
	validation.Inputs = value.Merge(validation.Inputs, value.Map{"repository_decisions": value.Map{"selection_fingerprint": "forged"}})
	if _, err := validationControllerRequest(validation); err == nil {
		t.Fatal("changed decision projection kept controller provenance")
	}
	write("src/new\nfile.go", "new source")
	q, err := runtime.decisionQuery(ctx, req)
	if err != nil || !value.Equal(q.Paths, []string{"README.md", "src/new\nfile.go"}) {
		t.Fatal(q, err)
	}
	after, err := runtime.selectDecisionContext(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	old := value.Obj(before.Inputs["repository_decisions"])
	fresh := value.Obj(after.Inputs["repository_decisions"])
	if old["selection_fingerprint"] == fresh["selection_fingerprint"] {
		t.Fatal("untracked source did not invalidate selection", old, fresh)
	}
	if _, err = runtime.afterDecisionLeaf(ctx, before, Outcome{Complete: true}); err == nil {
		t.Fatal("accepted selection captured before new source")
	}
	// Explicit task paths continue to describe the caller's chosen scope.
	q, err = runtime.decisionQuery(ctx, Request{Inputs: value.Map{"base": base, "paths": []any{"README.md"}}})
	if err != nil || !value.Equal(q.Paths, []string{"README.md"}) {
		t.Fatal(q, err)
	}
}

func TestAutomaticDecisionScopeUsesRepositoryRelativeUntrackedPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir(), Env: func(string) string { return "" }}
	gitRun := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	gitRun("init")
	gitRun("config", "user.name", "Fixture")
	gitRun("config", "user.email", "fixture@example.test")
	subdir := filepath.Join(dir, "pkg")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(subdir, "tracked.go")
	if err := os.WriteFile(tracked, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", ".")
	gitRun("commit", "-m", "initial")
	base := gitRun("rev-parse", "HEAD")
	for path, text := range map[string]string{tracked: "tracked edit", filepath.Join(subdir, "new.go"): "new source", filepath.Join(dir, "outside.go"): "outside task directory"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runtime := Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}}, Locations: loc, Repository: "github.com/o/r", Directory: subdir}
	q, err := runtime.decisionQuery(ctx, Request{Inputs: value.Map{"base": base}})
	if err != nil || !value.Equal(q.Paths, []string{"pkg/tracked.go", "pkg/new.go"}) {
		t.Fatal("automatic paths must use repository selectors and stay within the task directory", q, err)
	}
}

func TestDecisionToolsBindControllerRepositoryAndPR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir(), Env: func(string) string { return "" }}
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/fork/r.git"}} {
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	s, err := decisions.New(loc, "github.com/o/r", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:1", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Preserve callback order")); err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "source", Revision: 1, Constraint: "Preserve callback order", Rationale: "Consumers observe completion", UnsafeSimplification: "Swap callbacks", Consequence: "Consumers observe freed state", Scope: decisions.Scope{Statement: "Source files", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "directory", Path: "src"}}}}}, Status: "provisional", Sources: []string{"proof"}, DiscoveredAt: "2026-12-11T12:00:00Z", OverlayPR: "https://github.com/o/r/pull/1"}
	if _, err = s.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	tools := DecisionTools(loc, dir, decisions.ReadContext{Repository: s.Repository, PR: d.OverlayPR})
	for _, tool := range tools {
		if value.Obj(tool.InputSchema)["required"] != nil || !strings.Contains(tool.Description, "Omit directory") {
			t.Fatal("bound tool requires an external checkout argument", tool.Name, tool.InputSchema)
		}
	}
	if !value.Equal(decisions.ToolSchema("search_decisions")["required"], []string{"directory"}) {
		t.Fatal("standalone decision tool no longer requires a checkout")
	}
	query := value.Map{"paths": []string{"src/a.go"}, "pr": "https://github.com/fork/r/pull/99"}
	for _, directory := range []value.Map{nil, {"directory": ""}, {"directory": "."}, {"directory": dir}} {
		raw, _ := json.Marshal(value.Merge(query, directory))
		got, err := tools[0].Execute(ctx, raw)
		if err != nil {
			t.Fatal(directory, err)
		}
		ms := got.(value.Map)["matches"].([]decisions.Match)
		if len(ms) != 1 || ms[0].ID != d.ID || ms[0].Applicability != "applicable" {
			t.Fatal(directory, got)
		}
	}
	for _, directory := range []string{t.TempDir(), filepath.Dir(dir), ".github", "/"} {
		raw, _ := json.Marshal(value.Merge(query, value.Map{"directory": directory}))
		if _, err := tools[0].Execute(ctx, raw); err == nil || !strings.Contains(err.Error(), "restricted to the assigned repository") {
			t.Fatal("accepted another checkout", directory, err)
		}
	}
	c, _ := s.Read("")
	raw, _ := json.Marshal(value.Map{"id": d.ID, "snapshot": decisions.Snapshot(c)})
	if _, err = tools[1].Execute(ctx, raw); err != nil {
		t.Fatal(err)
	}
}

func TestSemanticMatcherRecoversMiddleBatchAndContinues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	s, err := decisions.New(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: config.Loader{Locations: loc}, Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
		if calls.Add(1) == 2 {
			// A relevant input changes during native execution. ManagedWorker must retain
			// the actual second-batch claim rather than accepting changed-input output.
			s.Policy.Authors = []string{"changed-during-investigation"}
		}
		return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"matched_ids":["scope"],"supported":true,"explanation":"fixture verification"}`}, nil
	})}
	docs := make([]decisions.ScopeDocument, 15)
	for n := range docs {
		docs[n] = decisions.ScopeDocument{ID: "scope", Text: fmt.Sprint(n) + strings.Repeat("s", 6000)}
	}
	first := &DecisionInvestigator{Base: base, Store: s, Locations: loc}
	if _, err := first.Match(ctx, "query", docs); err == nil || !strings.Contains(err.Error(), "inputs changed") || calls.Load() != 2 {
		t.Fatal("did not retain interrupted middle batch", err, calls.Load())
	}
	s.Policy = decisions.DefaultPolicy()
	store, err := tasks.NewRepository(loc, s.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	var recoverID, prefixKey, targetKey string
	var prefixResult any
	for key, raw := range value.Obj(before["entries"]) {
		entry := value.Obj(raw)
		if claim := value.Obj(entry["claim"]); claim != nil {
			recoverID = value.String(claim["id"])
			targetKey = key
		} else if entry["result"] != nil {
			prefixKey = key
			prefixResult = value.Clone(entry["result"])
		}
	}
	if recoverID == "" || prefixKey == "" {
		t.Fatal("missing actual retained claim or completed prefix")
	}
	recovery := &RecoveryState{}
	resumed := &DecisionInvestigator{Recovery: recovery, Base: base, Store: s, Locations: loc, Start: tasks.StartOptions{Recover: recoverID}}
	ids, err := resumed.Match(ctx, "query", docs)
	if err != nil || len(ids) != 1 || ids[0] != "scope" || calls.Load() != 5 {
		t.Fatal("recovery failed to reuse prefix and continue new batches", ids, err, calls.Load())
	}
	if resumed.Start.Recover != recoverID {
		t.Fatal("investigation mutated caller recovery options")
	}
	after, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	entries := value.Obj(after["entries"])
	if !value.Equal(value.Obj(entries[prefixKey])["result"], prefixResult) {
		t.Fatal("completed prefix result was replaced")
	}
	target := value.Obj(entries[targetKey])
	attempts := value.List(target["attempts"])
	if target["claim"] != nil || len(attempts) != 2 || value.Obj(attempts[0])["status"] != "interrupted" || value.Obj(attempts[1])["status"] != "complete" {
		t.Fatal("matching claim recovery was not retained", target)
	}
	fresh := &DecisionInvestigator{Base: base, Store: s, Locations: loc}
	if _, err := fresh.Match(ctx, "query", docs); err != nil || calls.Load() != 5 {
		t.Fatal("fresh-session reuse repeated semantic work", err, calls.Load())
	}
	// The same investigator serves other sequential decision phases, too.
	copied := resumed.copy()
	if _, err := copied.Investigate(ctx, "verify", value.Map{"constraint": "new phase"}); err != nil || calls.Load() != 6 {
		t.Fatal("consumed recovery leaked into another phase", err, calls.Load())
	}

	// The CLI shares recovery with the separate PR worker after investigation.
	prStore, err := tasks.New(loc, s.Repository, "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	resource := filepath.Join(t.TempDir(), "guidance")
	if err := storage.Atomic(resource, []byte("stable PR guidance")); err != nil {
		t.Fatal(err)
	}
	var prCalls int
	prWorker := &ManagedWorker{Store: prStore, Recovery: recovery, Start: resumed.Start, Spec: func(context.Context, Request) (value.Map, error) {
		return value.Map{"repository": prStore.Subject["repository"], "pr": prStore.Subject["pr"], "task": value.Map{"id": "review", "instructions": "Review after recovered investigation"}, "skill": value.Map{"identity": "test:review", "resources": value.Map{"guidance": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "fixture-v1", "passes": []any{}}}, nil
	}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		prCalls++
		text := `{"complete":true,"findings":[],"evidence":[]}`
		return recordManagedFixture(t, prStore, r, Outcome{Complete: true, Original: []byte(text), Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, Evidence: "pr-native", NativeReceipt: value.Map{"taskId": "pr-native", "text": text, "cost": value.Map{"status": "completed"}}}), nil
	})}
	if out, err := prWorker.Execute(ctx, Request{ID: "review", Role: "reviewer"}); err != nil || !out.Complete || prCalls != 1 {
		t.Fatal("consumed investigation recovery leaked into PR worker", out, err, prCalls)
	}
	if prWorker.Start.Recover != recoverID {
		t.Fatal("PR worker mutated caller options")
	}
	invalid := &DecisionInvestigator{Base: base, Store: s, Locations: loc, Start: tasks.StartOptions{Recover: "not-an-active-claim"}}
	if _, err := invalid.Match(ctx, "different query", docs); err == nil || calls.Load() != 6 {
		t.Fatal("unmatched recovery ID was silently discarded", err, calls.Load())
	}
}

func TestDecisionInvestigatorCheckoutPrerequisitesAndFreshReuse(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprint("during-execution=", during), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			root := t.TempDir()
			if _, err := tasks.Git(ctx, root, "init"); err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(root, "pkg")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			const prerequisite = "PREREQUISITE_TEXT_MUST_NOT_BE_DISCLOSED_OR_RETAINED"
			const ambient = "CHECKOUT_GUIDANCE_MUST_NOT_BYPASS_BROKER"
			setupWrite(t, root, "repo-tool.conf", prerequisite)
			setupWrite(t, root, "AGENTS.md", ambient)
			loader := config.Loader{Locations: loc}
			repo := "github.com/o/r"
			settings := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "environment": []any{value.Map{"name": "repo-tool.conf", "kind": "file", "required": true, "skills": []any{config.RepoDecisions}}, value.Map{"name": "unrelated-missing.conf", "kind": "file", "required": true, "skills": []any{"example:unrelated"}}}}}}
			path, err := loader.ScopePath(repo)
			if err != nil {
				t.Fatal(err)
			}
			if err := storage.Write(path, settings); err != nil {
				t.Fatal(err)
			}
			s, err := decisions.New(loc, repo, directory)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			base := &SDKWorker{Config: loader, Repository: repo, Directory: directory, Provider: agents.Codex, Model: "fixture-model"}
			base.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
				calls.Add(1)
				if r.Agent.Directory == directory || r.Agent.Directory == root || !strings.HasPrefix(r.Agent.Directory, s.Root+string(filepath.Separator)) {
					return agents.Response{}, fmt.Errorf("native investigator escaped isolation: %s", r.Agent.Directory)
				}
				entries, err := os.ReadDir(r.Agent.Directory)
				if err != nil || len(entries) != 0 {
					return agents.Response{}, fmt.Errorf("native session not private and empty: %v %v", entries, err)
				}
				payload, err := value.Object([]byte(r.Prompt))
				if err != nil {
					return agents.Response{}, err
				}
				encoded, _ := value.Canonical(value.Map{"prompt": payload, "agent": r.Agent.Instructions})
				if strings.Contains(string(encoded), prerequisite) || strings.Contains(string(encoded), ambient) {
					return agents.Response{}, fmt.Errorf("ambient/prerequisite text disclosed to native")
				}
				setup := value.Obj(payload["repository_setup"])
				requirements := value.List(setup["requirements"])
				currentFile, err := os.ReadFile(filepath.Join(root, "repo-tool.conf"))
				if err != nil {
					return agents.Response{}, err
				}
				if len(value.List(setup["sources"])) != 0 || len(requirements) != 1 || value.Obj(requirements[0])["fingerprint"] != value.Hash(currentFile) {
					return agents.Response{}, fmt.Errorf("missing compact checkout prerequisite observation: %v", setup)
				}
				allowed := map[string]bool{}
				for _, name := range []string{"read_decision_proof", "decision_git_history", "decision_source", "decision_pull_evidence", "decision_commit_pulls", "decision_find_statements", "read_decision_statement", "search_decisions", "get_decision", "resolve_decision_context", "search_knowledge", "get_knowledge", "resolve_knowledge_context"} {
					allowed[name] = true
				}
				if len(r.Agent.Tools) != len(allowed) {
					return agents.Response{}, fmt.Errorf("wrong broker tool count: %d", len(r.Agent.Tools))
				}
				for _, tool := range r.Agent.Tools {
					if !allowed[tool.Name] {
						return agents.Response{}, fmt.Errorf("unexpected native tool: %s", tool.Name)
					}
					delete(allowed, tool.Name)
				}
				if during {
					if err := storage.Atomic(filepath.Join(root, "repo-tool.conf"), []byte("Changed prerequisite during native execution")); err != nil {
						return agents.Response{}, err
					}
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"fixture","supported":true,"explanation":"independent source verification"}`}, nil
			})
			worker := DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: directory, Start: tasks.StartOptions{Run: "prerequisite-run", Cycle: "original-cycle"}}
			input := value.Map{"constraint": "Preserve independent proof checks"}
			first, err := worker.Investigate(ctx, "verify", input)
			store, openErr := tasks.NewRepository(loc, repo, directory)
			if openErr != nil {
				t.Fatal(openErr)
			}
			if during {
				if err == nil || calls.Load() != 1 {
					t.Fatal("changed prerequisite accepted or native result absent", first, err, calls.Load())
				}
				manifest, err := store.Read()
				if err != nil || len(value.Obj(manifest["entries"])) != 1 {
					t.Fatal(manifest, err)
				}
				for _, raw := range value.Obj(manifest["entries"]) {
					entry := value.Obj(raw)
					claim := value.Obj(entry["claim"])
					if !value.Text(claim["id"]) || len(value.List(entry["attempts"])) != 1 || claim["stale_result"] == nil {
						t.Fatal("acceptance lost original claim/attempt", entry)
					}
					retained, err := storage.Read(filepath.Join(store.Root, "results", value.String(value.Obj(claim["stale_result"])["file"])))
					if err != nil || !value.Text(retained["original"]) || !value.Text(value.Obj(retained["native_receipt"])["taskId"]) {
						t.Fatal("acceptance lost native original/receipt", retained, err)
					}
				}
				before := value.MustDigest(manifest)
				if _, err := worker.Investigate(ctx, "verify", input); err == nil || calls.Load() != 1 {
					t.Fatal("stale claim replayed without recovery", err, calls.Load())
				}
				after, err := store.Read()
				if err != nil || value.MustDigest(after) != before {
					t.Fatal("stale inspection changed identities/budgets", after, err)
				}
				return
			}
			if err != nil || calls.Load() != 1 || !value.Text(first["execution_evidence"]) {
				t.Fatal("valid checkout prerequisite blocked isolated investigator", first, err, calls.Load())
			}
			original, err := store.Read()
			if err != nil || len(value.Obj(original["entries"])) != 1 {
				t.Fatal(original, err)
			}
			savedOriginals := map[string]value.Map{}
			for key, raw := range value.Obj(original["entries"]) {
				saved, err := store.Saved(value.Obj(raw))
				if err != nil || !value.Text(saved["original"]) {
					t.Fatal(saved, err)
				}
				savedOriginals[key] = saved
			}
			second, err := worker.Investigate(ctx, "verify", input)
			if err != nil || calls.Load() != 1 || first["execution_evidence"] != second["execution_evidence"] {
				t.Fatal("unchanged prerequisite repeated native work/lost receipt", second, err, calls.Load())
			}
			for _, change := range []string{"changed", "missing", "malformed", "symlink"} {
				if err := os.Remove(filepath.Join(root, "repo-tool.conf")); err != nil {
					t.Fatal(err)
				}
				switch change {
				case "changed":
					setupWrite(t, root, "repo-tool.conf", "Changed prerequisite")
				case "malformed":
					setupWrite(t, root, "repo-tool.conf", "\x00invalid prerequisite")
				case "symlink":
					setupWrite(t, root, "other.conf", "replacement")
					if err := os.Symlink("other.conf", filepath.Join(root, "repo-tool.conf")); err != nil {
						t.Fatal(err)
					}
				}
				_, err := worker.Investigate(ctx, "verify", input)
				if err == nil || calls.Load() != 1 {
					t.Fatal("changed/unavailable prerequisite reused accepted work", change, err, calls.Load())
				}
				after, err := store.Read()
				if err != nil || !value.Equal(original, after) {
					t.Fatal("prerequisite refresh altered original identities/results/budgets", change, after, err)
				}
				for key, saved := range savedOriginals {
					current, err := store.Saved(value.Obj(value.Obj(after["entries"])[key]))
					if err != nil || !value.Equal(current, saved) {
						t.Fatal("prerequisite failure rewrote original native evidence", key, err)
					}
				}
				if change != "missing" {
					if err := os.Remove(filepath.Join(root, "repo-tool.conf")); err != nil {
						t.Fatal(err)
					}
				}
				setupWrite(t, root, "repo-tool.conf", prerequisite)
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
				if strings.Contains(string(data), prerequisite) || strings.Contains(string(data), ambient) {
					return fmt.Errorf("source text retained in private investigator state: %s", path)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := worker.Investigate(ctx, "verify", input); err != nil || calls.Load() != 1 {
				t.Fatal("restored exact prerequisite could not reuse original receipt", err, calls.Load())
			}
			// The existing controller cycle gate owns reassessment; a new cycle may
			// consume the changed prerequisite without rewriting prior native evidence.
			setupWrite(t, root, "repo-tool.conf", "Changed prerequisite for authorized reassessment")
			worker.Start.Cycle = "refreshed-cycle"
			refreshed, err := worker.Investigate(ctx, "verify", input)
			if err != nil || calls.Load() != 2 || refreshed["execution_evidence"] == first["execution_evidence"] {
				t.Fatal("new cycle did not refresh changed prerequisite", refreshed, err, calls.Load())
			}
			after, err := store.Read()
			if err != nil || len(value.Obj(after["entries"])) != 1 {
				t.Fatal(after, err)
			}
			state := value.Obj(value.Obj(after["runs"])["prerequisite-run"])
			if !value.Equal(state["cycles"], []any{"original-cycle", "refreshed-cycle"}) {
				t.Fatal("reassessment reset or repeated consumed cycle budget", state)
			}
			for key, saved := range savedOriginals {
				entry := value.Obj(value.Obj(after["entries"])[key])
				prior := value.Obj(value.Obj(original["entries"])[key])
				if len(value.List(entry["attempts"])) != 2 || !value.Equal(value.List(entry["attempts"])[0], value.List(prior["attempts"])[0]) || !value.Equal(value.Obj(entry["components"])["task"], value.Obj(prior["components"])["task"]) {
					t.Fatal("reassessment changed original identity or attempt", entry)
				}
				retained, err := storage.Read(filepath.Join(store.Root, "results", value.String(value.Obj(prior["result"])["file"])))
				if err != nil || !value.Equal(retained, saved) {
					t.Fatal("reassessment rewrote original native result/receipt", retained, err)
				}
			}
		})
	}
}

func TestSemanticMatcherContinuationScopesRetryToOwningRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	catalog, err := decisions.New(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := tasks.NewRepository(loc, catalog.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	files := t.TempDir()
	firstRuntime, secondRuntime := filepath.Join(files, "first-runtime"), filepath.Join(files, "second-runtime")
	if err := storage.Atomic(firstRuntime, []byte("first pinned runtime")); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(secondRuntime, []byte("second pinned runtime")); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	base := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
			if len(r.Agent.Tools) != 0 {
				return agents.Response{}, errors.New("semantic search must remain tool-free")
			}
			switch calls.Add(1) {
			case 2:
				return agents.Response{Structured: json.RawMessage(`{"complete":false,"matched_ids":[]}`)}, nil
			case 4:
				// Retain a genuine active claim when the admitted resource changes
				// in flight, using only the synthetic local runtime file.
				if err := storage.Atomic(firstRuntime, []byte("moved during native work")); err != nil {
					return agents.Response{}, err
				}
			}
			return agents.Response{Structured: json.RawMessage(`{"complete":true,"matched_ids":["scope"]}`)}, nil
		}),
	}
	first := DecisionInvestigator{Base: base, Store: catalog, Locations: loc, runtimeResource: firstRuntime,
		Start: tasks.StartOptions{Run: tasks.ID(), Cycle: tasks.ID()}}
	second := DecisionInvestigator{Base: base, Store: catalog, Locations: loc, runtimeResource: secondRuntime,
		Start: tasks.StartOptions{Run: tasks.ID(), Cycle: tasks.ID()}}
	docs := []decisions.ScopeDocument{{ID: "scope", Text: "Captured behavior and scope."}}
	taskKey := func(query string) string {
		id := investigationID("semantic-search", value.Map{"semantic_identity": []any{query, value.MustDigest(docs), 0}})
		return tasks.Key(store.Subject, id, config.RepoDecisions, nil)
	}
	read := func() value.Map {
		t.Helper()
		m, err := store.Read()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	entry := func(m value.Map, query string) value.Map {
		return value.Obj(value.Obj(m["entries"])[taskKey(query)])
	}
	retry := tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
	if _, err := first.Match(ctx, "same query", docs); err != nil || calls.Load() != 1 {
		t.Fatal("first run did not retain a terminal semantic search", err, calls.Load())
	}
	prior := value.Clone(entry(read(), "same query")).(value.Map)
	originalResult, err := store.CompletedNativeReport(prior)
	if err != nil {
		t.Fatal(err)
	}
	equivalent := second.copy()
	equivalent.runtimeResource = firstRuntime
	if _, err := equivalent.Match(retry, "same query", docs); err != nil || calls.Load() != 1 {
		t.Fatal("current result was not reusable by another run", err, calls.Load())
	}

	if _, err := second.Match(retry, "same query", docs); err == nil || !strings.Contains(err.Error(), "investigator incomplete") || calls.Load() != 2 {
		t.Fatal("foreign terminal task suppressed fresh work on the second runtime", err, calls.Load())
	}
	firstSecond := read()
	attempts := value.List(entry(firstSecond, "same query")["attempts"])
	if len(attempts) != 2 || value.Obj(attempts[1])["run"] != second.Start.Run ||
		value.Obj(attempts[1])["cycle"] != second.Start.Cycle || !value.Equal(value.Obj(attempts[0]), value.List(prior["attempts"])[0]) {
		t.Fatal("first attempt in the second run changed original history or ownership")
	}
	budget := value.Obj(value.Obj(firstSecond["runs"])[second.Start.Run])
	if len(value.Obj(budget["retries"])) != 0 {
		t.Fatal("fresh work consumed a retry on a foreign attempt")
	}
	if _, err := second.Match(tasks.WithContinuation(ctx, tasks.Continuation{}), "same query", docs); err == nil ||
		!strings.Contains(err.Error(), "same-cycle work requires retry") || calls.Load() != 2 {
		t.Fatal("continuation without retry repeated a current-run incomplete attempt", err, calls.Load())
	}
	if _, err := second.Match(retry, "same query", docs); err != nil || calls.Load() != 3 {
		t.Fatal("owned same-run retry did not finish", err, calls.Load())
	}
	retried := read()
	budget = value.Obj(value.Obj(retried["runs"])[second.Start.Run])
	if value.Int(value.Obj(budget["retries"])[second.Start.Cycle+":"+taskKey("same query")]) != 1 ||
		len(value.List(entry(retried, "same query")["attempts"])) != 3 {
		t.Fatal("same-run retry was not charged to the original cycle")
	}
	if retained, err := store.CompletedNativeReport(prior); err != nil || !value.Equal(retained, originalResult) {
		t.Fatal("the original result was not preserved", err)
	}

	if _, err := first.Match(ctx, "active claim", docs); err == nil || !strings.Contains(err.Error(), "inputs changed") || calls.Load() != 4 {
		t.Fatal("first run did not retain a native claim", err, calls.Load())
	}
	before := read()
	foreign := value.Obj(entry(before, "active claim")["claim"])
	claimID := value.String(foreign["id"])
	if claimID == "" || foreign["run"] != first.Start.Run {
		t.Fatal("missing first run's retained claim")
	}
	if _, err := second.Match(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true, Recover: claimID}), "active claim", docs); err == nil ||
		calls.Load() != 4 || !value.Equal(before, read()) {
		t.Fatal("foreign recovery changed the manifest or started native work", err, calls.Load())
	}
	if err := storage.Atomic(firstRuntime, []byte("first pinned runtime")); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Match(tasks.WithContinuation(ctx, tasks.Continuation{Recover: claimID}), "active claim", docs); err != nil || calls.Load() != 5 {
		t.Fatal("matching owned recovery did not complete", err, calls.Load())
	}
}

func TestDecisionInvestigationRejectsUnusableReportsBeforeRetention(t *testing.T) {
	t.Parallel()
	s, err := decisions.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	area := decisions.Area{ID: "routing", Revision: 1, Name: "Routing", Description: "Routes requests", Includes: []string{"requests"}, ConfusedWith: []string{}, Anchors: []string{"src"}}
	for _, tc := range []struct {
		id, anchor string
		valid      bool
	}{
		{"routing", "src", true}, {"invalid id", "src", false}, {"routing", "../src", false},
	} {
		area.ID, area.Anchors[0] = tc.id, tc.anchor
		err := validateInvestigationReport(s, "plan-areas", nil, value.Map{"areas": []any{area}})
		if (err == nil) != tc.valid {
			t.Fatal(area, err)
		}
	}
	input := value.Map{"interval": decisions.Interval{ID: "interval"}}
	d := decisions.Decision{Constraint: "Keep routing", Rationale: " ", UnsafeSimplification: "Remove routing", Consequence: "Wrong destination", Scope: decisions.Scope{Statement: "All routes", Clauses: []decisions.Clause{{RepositoryWide: true}}}}
	for _, phase := range []string{"discover", "maintenance"} {
		if err := validateInvestigationReport(s, phase, input, value.Map{"candidates": []any{d}, "boundaries": []any{}, "questions": []any{}}); err == nil {
			t.Fatal(phase, "accepted whitespace-only rationale")
		}
	}
	if err := validateInvestigationReport(s, "maintenance", nil, value.Map{"candidates": []any{}, "questions": []any{value.Map{"kind": "scope", "text": "Which path?"}}}); err != nil {
		t.Fatal("valid maintenance question rejected", err)
	}
	for _, question := range []any{false, value.Map{"text": ""}} {
		if err := validateInvestigationReport(s, "maintenance", nil, value.Map{"candidates": []any{}, "questions": []any{question}}); err == nil {
			t.Fatal("accepted malformed maintenance question", question)
		}
	}
}

func TestDecisionActionsRejectPartialQueries(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Repository: "github.com/o/r", Directory: t.TempDir(), Engine: &Engine{Config: config.Loader{Locations: loc}}}
	for _, action := range []string{"search", "resolve"} {
		for _, paths := range []any{"src", []any{"src", false}, []string{"../src"}, make(chan int)} {
			out, err := r.decisions(t.Context(), Request{Inputs: value.Map{"action": action, "paths": paths}})
			if err == nil || out.Complete || out.Report["complete"] == true {
				t.Fatal("invalid query reported complete", action, paths, out, err)
			}
		}
	}
}

func TestDecisionActionsUseInvocationModel(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Repository: "github.com/o/r", Engine: &Engine{Config: config.Loader{Locations: loc}}}
	s, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(t.Context(), "", func(c *decisions.Catalog) error {
		c.Decisions["routing"] = []decisions.Decision{{ID: "routing", Revision: 1, Constraint: "Keep routing", Status: "provisional", Scope: decisions.Scope{Clauses: []decisions.Clause{{RepositoryWide: true}}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	base := &SDKWorker{Config: r.Engine.Config, Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
		calls++
		if request.Agent.Model != "claude-override" {
			return agents.Response{}, fmt.Errorf("unexpected model %q", request.Agent.Model)
		}
		return agents.Response{Structured: json.RawMessage(`{"complete":true,"matched_ids":["routing"]}`)}, nil
	})}
	r.DecisionWorker = &DecisionInvestigator{Base: base, Locations: loc}
	for _, action := range []string{"search", "resolve"} {
		out, err := r.decisions(t.Context(), Request{Inputs: value.Map{"action": action, "query": action + " routes"}, Invocation: config.Invocation{Agent: value.Map{"model": "claude-override"}}})
		if err != nil || !out.Complete {
			t.Fatal(action, err)
		}
	}
	if calls != 2 || r.DecisionWorker.Agent != nil {
		t.Fatal("invocation model was ignored or leaked", calls)
	}
}

func TestDiscoveryRejectsUnusableBoundariesBeforeRetention(t *testing.T) {
	t.Parallel()
	s, err := decisions.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	input := value.Map{"interval": decisions.Interval{ID: "fixture"}}
	for _, q := range []decisions.Question{{}, {Kind: "intent", Text: " "}, {Kind: "contradictions", Text: "Which scope?"}} {
		report := value.Map{"candidates": []any{}, "boundaries": []any{q}}
		if err := validateInvestigationReport(s, "discover", input, report); err == nil {
			t.Fatal("invalid discovery question accepted", q)
		}
	}
}
