package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func configRequestFixture(t *testing.T) (*Runtime, Request) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	e := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
	r := &Runtime{Engine: e, Repository: e.Repository, Locations: loc}
	r.Bind()
	return r, Request{ID: "inspect", Invocation: config.Invocation{Skill: "dk-workflows:dk-config", Instructions: "What is the CI timeout?"}, Inputs: value.Map{"action": "request"}}
}

func TestNativeConfigurationInspection(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			r, req := configRequestFixture(t)
			calls := 0
			w := &SDKWorker{Provider: provider, Directory: t.TempDir(), Config: r.Engine.Config, Repository: r.Repository}
			w.ToolsContext = func(context.Context, Request) ([]agents.Tool, error) { return nil, errors.New("unexpected tool setup") }
			r.Engine.Worker = w
			w.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				calls++
				if !strings.Contains(native.Prompt, req.Invocation.Instructions) || len(native.Agent.Tools) != 0 {
					return agents.Response{}, errors.New("configuration ask or capabilities changed")
				}
				report := value.Map{"complete": true, "summary": "CI timeout", "findings": []any{}, "evidence": []any{"current"}}
				if calls == 1 {
					report["target_skill"] = "dk-workflows:dk-ci"
				} else {
					if !strings.Contains(native.Prompt, "timeout_seconds") {
						return agents.Response{}, errors.New("no effective settings")
					}
					report["kind"] = "inspect"
				}
				checklist := []any{}
				for _, id := range []string{"scope", "evidence", "validation", "deliverables"} {
					checklist = append(checklist, value.Map{"id": id, "status": "completed", "evidence": []any{"current"}})
				}
				report["checklist"] = checklist
				raw, _ := json.Marshal(report)
				return agents.Response{Text: string(raw)}, nil
			})
			out, err := r.Engine.Execute(t.Context(), req)
			if err != nil || !out.Complete || calls != 2 || out.Report["applied"] != false || value.Int(value.Obj(value.Obj(out.Report["current"])["options"])["timeout_seconds"]) != 1800 {
				t.Fatal(out, err, calls)
			}
			path, _ := r.Locations.Path("tasks")
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("inspection created history", err)
			}
		})
	}
}

func TestNativeConfigurationProposals(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"valid", "invalid", "outside", "changed", "clarify", "no-worker", "preference"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, req := configRequestFixture(t)
			req.Inputs["skill"] = "dk-workflows:dk-ci"
			req.Invocation.Instructions = "Set this repository CI timeout to 77 seconds"
			if mode == "outside" {
				r.Engine.Upstream = "github.com/up/r"
			}
			if mode == "preference" {
				r.Directory = t.TempDir()
				req.Invocation.Skill = "dk-workflows:dk-preferences"
				req.Invocation.Instructions = "Use explicit errors"
				delete(req.Inputs, "skill")
			}
			r.Engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				if child.Inputs["original_ask"] != req.Invocation.Instructions || child.Role != "configuration-agent" {
					return Outcome{}, errors.New("lost assignment")
				}
				report := value.Map{"kind": "propose", "summary": "proposed", "scope": "repository", "options": value.Map{"timeout_seconds": 77}, "applied": true}
				switch mode {
				case "invalid":
					report["options"] = value.Map{"timeout_seconds": -1}
				case "outside":
					report["scope"] = "upstream"
				case "changed":
					path, _ := r.Engine.Config.ScopePath(r.Repository)
					if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 99}}}}); err != nil {
						return Outcome{}, err
					}
				case "clarify":
					report["kind"] = "clarify"
				case "preference":
					report["changes"] = value.Map{"upsert": []any{value.Map{"id": "one", "owner": value.Map{"type": "user"}, "prompt": "Use explicit errors", "scope": value.Map{"include": []any{value.Map{"type": "glob", "path": "src/**/*.go"}}, "exclude": []any{}}}}}
				}
				return complete(child, report), nil
			})
			if mode == "no-worker" {
				r.Engine.Worker = nil
			}
			out, err := r.Engine.Execute(t.Context(), req)
			if out.Complete {
				t.Fatal("unapplied request reported complete", out)
			}
			if mode == "invalid" || mode == "outside" || mode == "changed" || mode == "no-worker" {
				if err == nil {
					t.Fatal("unsafe proposal accepted", out)
				}
				return
			}
			if err != nil || out.Report["applied"] != false || out.State != "blocked" {
				t.Fatal(out, err)
			}
			root, _ := r.Locations.Path("config")
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("proposal wrote settings", err)
			}
			if mode == "preference" && value.Obj(out.Report["proposal"])["repository"] != "remote:github.com/o/r" {
				t.Fatal(out)
			}
			if mode == "valid" {
				a, err := config.DecodeAdmission(out.Report["admission"])
				if err != nil || a.Scope != r.Repository || a.Request != req.Invocation.Instructions || a.Expected != value.MustDigest(value.Map{}) {
					t.Fatal(a, err)
				}
				if _, err = r.Engine.Config.Admit(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestConfigurationInspectionRetainsNativeReceipt(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	calls := 0
	run := func() (Outcome, error) {
		w := f.worker()
		w.Backend = leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
			calls++
			report := completionFixtureReport(value.Map{"complete": true, "kind": "inspect", "summary": "CI settings", "findings": []any{}, "evidence": []any{"current"}})
			b, err := value.Canonical(report)
			return agents.Response{Text: string(b)}, err
		})
		e := &Engine{Config: f.loader, Repository: w.Repository, Lifecycle: f.control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
			return w.ContinuationCapture(ctx, r, "fixture-external-runtime-contract")
		}}
		runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory, Repository: e.Repository}
		runtime.Bind()
		req := Request{ID: f.id, Invocation: config.Invocation{Skill: "dk-workflows:dk-config", Instructions: "Explain CI settings"}, Inputs: value.Map{"action": "request", "skill": "dk-workflows:dk-ci"}}
		return e.Execute(t.Context(), req)
	}
	out, err := run()
	if err != nil || !out.Complete || calls != 1 {
		t.Fatal(out, err, calls)
	}
	f.control, err = tasks.OpenWorkflow(f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.control.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err = run()
	if err != nil || !out.Complete || calls != 1 {
		t.Fatal(out, err, calls)
	}
}

func TestConfigurationApprovalAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"approved", "stale", "interrupted", "reset", "clarify", "batch", "cancel", "settled", "settled-clarify"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeContinuationFixture(t)
			calls := 0
			runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				control, err := tasks.OpenWorkflow(f.loc, id, in.Directory)
				if err != nil {
					return nil, err
				}
				w := f.worker()
				w.Repository = ""
				if mode == "interrupted" && calls > 0 {
					// Model a stop after the settings write but before the root result.
					if err = control.Transition(ctx, "running"); err != nil {
						return nil, err
					}
					state, err := storage.Read(filepath.Join(control.Root, "control.json"))
					if err != nil {
						return nil, err
					}
					root := value.Obj(value.Obj(state["tasks"])[id])
					if _, err = control.BeginObservation(ctx, id, value.String(root["identity"]), value.Obj(root["consumed"])); err != nil {
						return nil, err
					}
					permit, err := plugin.ApprovedConfiguration(ctx, control, id, in.Request, "", "")
					if err != nil || permit == nil {
						return nil, errors.Join(err, errors.New("missing permit"))
					}
					if _, err = f.loader.AdmitProposal(ctx, permit.Admission, permit.Revisions); err != nil {
						return nil, err
					}
					if err = control.Resume(ctx); err != nil {
						return nil, err
					}
				}
				w.Backend = leafBackend(func(_ context.Context, native agents.Request) (agents.Response, error) {
					calls++
					report := completionFixtureReport(value.Map{"complete": true, "kind": "propose", "summary": "Change timeout", "scope": "user", "options": value.Map{"timeout_seconds": 77}, "findings": []any{}, "evidence": []any{"current"}})
					if mode == "batch" {
						delete(report, "scope")
						delete(report, "options")
						report["summary"] = "Set completion and PR size"
						if calls == 1 {
							report["domains"] = []any{"completion", "pr-size"}
						} else {
							report["operations"] = []any{
								value.Map{"domain": "completion", "scope": "user", "action": "set", "value": "Check the final diff"},
								value.Map{"domain": "pr-size", "scope": "user", "action": "set", "value": value.Map{"added_lines_threshold": 750}},
							}
						}
					}
					if mode == "clarify" || mode == "settled-clarify" {
						if calls > 1 && !strings.Contains(native.Prompt, "personal scope") {
							return agents.Response{}, errors.New("lost first answer")
						}
						if calls > 2 && !strings.Contains(native.Prompt, "77 seconds") {
							return agents.Response{}, errors.New("lost second answer")
						}
						if calls <= 2 {
							report["kind"] = "clarify"
							report["summary"] = []string{"Which scope?", "Which timeout?"}[calls-1]
							delete(report, "options")
						}
					}
					if mode == "reset" {
						delete(report, "options")
						report["reset"] = value.Map{"target": "options"}
						report["summary"] = "Restore default commit message options"
					}
					b, err := value.Canonical(report)
					return agents.Response{Text: string(b)}, err
				})
				e := &Engine{Config: f.loader, Lifecycle: control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
					return w.ContinuationCapture(ctx, r, "fixture-external-runtime-contract")
				}}
				runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory}
				runtime.Bind()
				out, err := e.Execute(ctx, Request{ID: id, Invocation: config.Invocation{Skill: in.Skill, Instructions: in.Request, Options: in.Options}, Inputs: in.Inputs})
				return value.Obj(value.Clone(out)), err
			}
			m := finalManager(t, f.loc, runner)
			ctx := t.Context()
			skill, ask := "dk-workflows:dk-ci", "Set my CI timeout to 77 seconds"
			if mode == "clarify" || mode == "settled-clarify" {
				ask = "Change the CI timeout"
			}
			if mode == "reset" {
				skill, ask = "dk-workflows:dk-commit-message", "Reset my commit message options"
			}
			inputs := value.Map{"skill": skill}
			if mode == "settled" || mode == "settled-clarify" {
				inputs["apply_settled"] = true
			}
			if mode == "batch" {
				ask = "Set my PR threshold to 750 added lines and my completion prompt to Check the final diff"
				inputs = value.Map{}
			}
			accepted, err := m.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-config", Request: ask, Directory: f.directory, Inputs: inputs, ReuseContract: "fixture-external-runtime-contract"})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			row := finalWait(t, m, id)
			finalClose(t, m)
			if mode == "settled" {
				if row["state"] != "succeeded" || calls != 1 {
					t.Fatal(row, calls)
				}
				got, err := f.loader.Effective(skill, "", "", nil)
				if err != nil || !value.Equal(got.Options["timeout_seconds"], 77) {
					t.Fatal(got, err)
				}
				m = finalManager(t, f.loc, runner)
				if _, err = m.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
					t.Fatal(err)
				}
				replay := finalWait(t, m, id)
				finalClose(t, m)
				if replay["state"] != "succeeded" || calls != 1 {
					t.Fatal(replay, calls)
				}
				return
			}
			q := value.Obj(value.Obj(value.Obj(row["result"])["report"])["configuration_question"])
			if row["state"] != "blocked" || q == nil {
				t.Fatal(row)
			}
			m = finalManager(t, f.loc, runner)
			control := func(action, reason string, a policies.Answer) (value.Map, error) {
				return m.ConfigurationControl(ctx, id, f.directory, "", action, a, reason)
			}
			if _, err = m.ConfigurationControl(ctx, id, t.TempDir(), "", "status", policies.Answer{}, ""); err == nil {
				t.Fatal("foreign checkout")
			}
			if status, err := control("status", "", policies.Answer{}); err != nil || status["state"] != "blocked" {
				t.Fatal(status, err)
			}
			if mode == "approved" {
				for section, want := range map[string]any{"ask": ask, "question": q, "admission": value.Obj(value.Obj(row["result"])["report"])["admission"]} {
					got, err := control(section, "", policies.Answer{})
					if err != nil || !value.Equal(got[section], want) {
						t.Fatal(section, got, err)
					}
				}
			}
			if mode == "cancel" {
				if _, err := control("cancel", "", policies.Answer{}); err == nil {
					t.Fatal("no reason")
				}
				for range 2 {
					status, err := control("cancel", "No longer needed", policies.Answer{})
					if err != nil || status["state"] != "canceled" {
						t.Fatal(status, err)
					}
					finalClose(t, m)
					m = finalManager(t, f.loc, runner)
				}
				listed, err := m.ListConfiguration(ctx, f.directory, plugin.ConfigurationFilter{Limit: 1, State: "canceled"})
				if err != nil || len(value.List(value.Clone(listed["requests"]))) != 1 {
					t.Fatal(listed, err)
				}
				if _, err := control("cancel", "Different", policies.Answer{}); err == nil {
					t.Fatal("changed reason")
				}
				if _, err := m.Resume(ctx, id, tasks.Continuation{Retry: true}); err == nil {
					t.Fatal("canceled request resumed")
				}
				finalClose(t, m)
				return
			}
			if mode == "clarify" || mode == "settled-clarify" {
				for _, excerpt := range []string{"personal scope", "77 seconds"} {
					if q["purpose"] != "clarification" {
						t.Fatal(row)
					}
					clarification := policies.Answer{Question: value.String(q["question"]), Governing: value.String(q["governing"]), Statement: "I want " + excerpt, Interpretation: excerpt, Permit: true}
					if _, err = control("answer", "", clarification); err == nil {
						t.Fatal("clarification accepted a permit")
					}
					clarification.Permit = false
					for range 2 {
						if _, err = control("answer", "", clarification); err != nil {
							t.Fatal(err)
						}
					}
					clarification.Statement = "Use " + excerpt
					if _, err = control("answer", "", clarification); err == nil {
						t.Fatal("replaced clarification")
					}
					finalClose(t, m)
					m = finalManager(t, f.loc, runner)
					if _, err = control("resume", "", policies.Answer{}); err != nil {
						t.Fatal(err)
					}
					row = finalWait(t, m, id)
					finalClose(t, m)
					if mode == "settled-clarify" && excerpt == "77 seconds" {
						got, err := f.loader.Effective(skill, "", "", nil)
						if err != nil || row["state"] != "succeeded" || calls != 3 || !value.Equal(got.Options["timeout_seconds"], 77) {
							t.Fatal(row, calls, err)
						}
						return
					}
					q = value.Obj(value.Obj(value.Obj(row["result"])["report"])["configuration_question"])
					if row["state"] != "blocked" || q == nil || q["question"] == clarification.Question {
						t.Fatal(row)
					}
					m = finalManager(t, f.loc, runner)
				}
			}
			admission := value.Obj(value.Obj(value.Obj(row["result"])["report"])["admission"])
			if len(admission) == 0 {
				t.Fatal(row)
			}
			if _, err = m.ApplyConfiguration(ctx, id, f.directory, "", admission); err == nil {
				t.Fatal("missing approval")
			}
			answer := policies.Answer{Question: value.String(q["question"]), Statement: "Yes, apply the proposed operation", Interpretation: "apply the proposed operation", Permit: true}
			if _, err = m.Answer(ctx, id, answer); err == nil {
				t.Fatal("missing governing digest accepted")
			}
			answer.Governing = value.String(q["governing"])
			for range 2 {
				if _, err = m.Answer(ctx, id, answer); err != nil {
					t.Fatal(err)
				}
			}
			answer.Statement = "Please apply the proposed operation"
			if _, err = m.Answer(ctx, id, answer); err == nil {
				t.Fatal("changed permit accepted")
			}
			finalClose(t, m)
			path, _ := f.loader.ScopePath("")
			raw, err := storage.Read(path)
			if err != nil || value.Obj(raw["skill_defaults"])["dk-workflows:dk-ci"] != nil {
				t.Fatal(raw, err)
			}
			if mode == "stale" {
				f.settings(t, 85, "new", false)
			}
			if mode == "batch" {
				snapshot, err := f.loader.DomainSnapshot([]string{"completion", "pr-size"}, "", "")
				if err != nil {
					t.Fatal(err)
				}
				for _, layers := range snapshot {
					if value.Obj(value.Obj(layers)["user"])["revision"] != "absent" {
						t.Fatal("batch applied before resume")
					}
				}
			}
			before, _ := storage.Read(path)
			m = finalManager(t, f.loc, runner)
			if mode == "approved" || mode == "batch" || mode == "stale" || mode == "reset" {
				changed := value.Obj(value.Clone(admission))
				if mode == "batch" {
					value.Obj(value.List(value.Obj(changed["batch"])["operations"])[0])["value"] = "unapproved"
				} else {
					changed["id"] = tasks.ID()
				}
				if _, err = m.ApplyConfiguration(ctx, id, f.directory, "", changed); err == nil {
					t.Fatal("changed operation")
				}
				if _, err = m.ApplyConfiguration(ctx, id, t.TempDir(), "", admission); err == nil {
					t.Fatal("changed checkout")
				}
				if _, err = m.ApplyConfiguration(ctx, id, f.directory, "https://github.com/o/r/pull/1", admission); err == nil {
					t.Fatal("changed PR")
				}
				_, err = m.ApplyConfiguration(ctx, id, f.directory, "", admission)
			} else {
				_, err = m.Resume(ctx, id, tasks.Continuation{Retry: true})
			}
			if err != nil {
				t.Fatal(err)
			}
			row = finalWait(t, m, id)
			finalClose(t, m)
			if mode == "approved" || mode == "batch" {
				m = finalManager(t, f.loc, runner)
				replay, err := m.ApplyConfiguration(ctx, id, f.directory, "", admission)
				if err == nil {
					replay = finalWait(t, m, id)
				}
				if err != nil || replay["state"] != "succeeded" {
					t.Fatal(replay, err)
				}
				finalClose(t, m)
			}
			after, err := storage.Read(path)
			wantCalls := 1
			if mode == "batch" {
				wantCalls = 2
			}
			if mode == "clarify" || mode == "settled-clarify" {
				wantCalls = 3
			}
			if err != nil || calls != wantCalls {
				t.Fatal(calls, err, row)
			}
			if mode == "stale" {
				if row["state"] == "succeeded" || !value.Equal(before, after) {
					t.Fatal(row, after)
				}
			} else if mode == "batch" {
				snapshot, err := f.loader.DomainSnapshot([]string{"completion", "pr-size"}, "", "")
				if err != nil || row["state"] != "succeeded" || !value.Equal(before, after) {
					t.Fatal(row, err)
				}
				completion := value.Obj(value.Obj(snapshot["completion"])["user"])["value"]
				size := value.Obj(value.Obj(value.Obj(snapshot["pr-size"])["user"])["value"])
				if completion != "Check the final diff" || !value.Equal(value.Obj(size["pr_size"])["added_lines_threshold"], 750) {
					t.Fatal(snapshot)
				}
			} else if mode == "reset" {
				prior := value.Obj(value.Obj(before["skill_defaults"])[skill])
				if prior["options"] == nil {
					t.Fatal("reset applied before resume")
				}
				delete(prior, "options")
				if row["state"] != "succeeded" || !value.Equal(before, after) {
					t.Fatal(row, after)
				}
			} else if row["state"] != "succeeded" || !value.Equal(value.Obj(value.Obj(value.Obj(after["skill_defaults"])["dk-workflows:dk-ci"])["options"])["timeout_seconds"], 77) {
				t.Fatal(row, after)
			}
		})
	}
}

func TestConfigurationBehaviorProposal(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"append", "unknown", "mixed", "empty", "multiple", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			r, req := configRequestFixture(t)
			req.Inputs["skill"] = "dk-workflows:dk-ci"
			req.Invocation.Instructions = "Append Check each log to CI failure diagnosis for this repository"
			r.Engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				if !value.Equal(value.Obj(child.Inputs["current"])["behavior_roles"], []string{"default", "failure-diagnosis"}) {
					return Outcome{}, errors.New("missing installed roles")
				}
				roles := value.Map{"failure-diagnosis": value.Map{"append": "Check each log"}}
				report := value.Map{"kind": "propose", "summary": "Update CI guidance", "scope": "repository", "behavior": roles}
				switch mode {
				case "unknown":
					report["behavior"] = value.Map{"unknown": value.Map{"append": "Check each log"}}
				case "mixed":
					report["options"] = value.Map{"timeout_seconds": 59}
				case "empty":
					roles["failure-diagnosis"] = value.Map{}
				case "multiple":
					roles["default"] = value.Map{"append": "Check each log"}
				case "unsupported":
					roles["failure-diagnosis"] = value.Map{"command": "unknown"}
				}
				return complete(child, report), nil
			})
			out, err := r.Engine.Execute(t.Context(), req)
			if mode != "append" {
				if err == nil {
					t.Fatal("unexpected proposal", out)
				}
				return
			}
			if err != nil || out.Complete || out.State != "blocked" {
				t.Fatal(out, err)
			}
			a, err := config.DecodeAdmission(out.Report["admission"])
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Engine.Config.Admit(t.Context(), a); err != nil {
				t.Fatal(err)
			}
			got, err := r.Engine.Config.Behavior("dk-workflows:dk-ci", "failure-diagnosis", r.Repository, "", nil, nil)
			if err != nil || !strings.HasSuffix(got.Prompt, "\n\nCheck each log") {
				t.Fatal(got, err)
			}
		})
	}
}

func TestConfigurationTargetAndPreferenceClarifications(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows:dk-config", "dk-workflows:dk-preferences"} {
		t.Run(skill, func(t *testing.T) {
			f := newNativeContinuationFixture(t)
			calls := 0
			runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				w, err := tasks.OpenWorkflow(f.loc, id, in.Directory)
				if err != nil {
					return nil, err
				}
				worker := workerFunc(func(_ context.Context, child Request) (Outcome, error) {
					calls++
					if calls == 1 {
						return complete(child, value.Map{"kind": "clarify", "summary": "Which task?"}), nil
					}
					prior := value.List(child.Inputs["clarifications"])
					if len(prior) != 1 || value.Obj(prior[0])["excerpt"] != "CI checks" || child.Inputs["original_ask"] != in.Request {
						return Outcome{}, errors.New("missing clarification")
					}
					if child.Inputs["catalog"] != nil {
						return complete(child, value.Map{"target_skill": "dk-workflows:dk-ci", "summary": "CI checks"}), nil
					}
					return complete(child, value.Map{"kind": "inspect", "summary": "Current settings"}), nil
				})
				e := &Engine{Config: f.loader, Lifecycle: w, Worker: worker, Repository: "github.com/o/r"}
				runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory, Repository: e.Repository}
				runtime.Bind()
				out, err := e.Execute(ctx, Request{ID: id, Invocation: config.Invocation{Skill: skill, Instructions: in.Request}, Inputs: in.Inputs})
				return value.Obj(value.Clone(out)), err
			}
			ctx := t.Context()
			m := finalManager(t, f.loc, runner)
			row, err := m.Start(ctx, plugin.Input{Skill: skill, Request: "Explain my defaults", Directory: f.directory, PR: "https://github.com/o/r/pull/1"})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(row["id"])
			row = finalWait(t, m, id)
			finalClose(t, m)
			q := value.Obj(value.Obj(value.Obj(row["result"])["report"])["configuration_question"])
			if q["purpose"] != "clarification" {
				t.Fatal(row)
			}
			m = finalManager(t, f.loc, runner)
			answer := policies.Answer{Question: value.String(q["question"]), Governing: value.String(q["governing"]), Statement: "I meant CI checks", Interpretation: "CI checks"}
			if _, err = m.Answer(ctx, id, answer); err != nil {
				t.Fatal(err)
			}
			if _, err = m.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
			row = finalWait(t, m, id)
			finalClose(t, m)
			expected := 2
			if skill == "dk-workflows:dk-config" {
				expected = 3
			}
			if row["state"] != "succeeded" || calls != expected {
				t.Fatal(row, calls)
			}
		})
	}
}

func TestConfigurationAgentRoleAndAsk(t *testing.T) {
	t.Parallel()
	r, req := configRequestFixture(t)
	req.Inputs["skill"] = "dk-workflows:dk-ci"
	path, err := r.Engine.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Map{"instructions": "Supplementary guidance", "behavior": value.Map{
		"default":             value.Map{"override": "Wrong role"},
		"configuration-agent": value.Map{"override": "Scoped role text", "append": "Appended guidance"},
	}}
	if err = storage.Write(path, value.Map{"skill_defaults": value.Map{req.Invocation.Skill: entry}}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r.Engine.Worker = workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		calls++
		if !child.configurationOnly || child.Role != "configuration-agent" || child.Inputs["original_ask"] != req.Invocation.Instructions || !strings.Contains(child.Invocation.Instructions, "Scoped role text\n\nAppended guidance") || strings.Contains(child.Invocation.Instructions, "Wrong role") || !strings.Contains(child.Invocation.Instructions, "Supplementary guidance") {
			return Outcome{}, errors.New("configuration assignment lost its role or source")
		}
		return complete(child, value.Map{"kind": "inspect", "summary": "Resolved CI defaults"}), nil
	})
	out, err := r.Engine.Execute(t.Context(), req)
	if err != nil || !out.Complete || calls != 1 {
		t.Fatal(out, err, calls)
	}
	req.Invocation.Instructions = ""
	if _, err = r.Engine.Execute(t.Context(), req); err == nil || calls != 1 {
		t.Fatal("saved guidance supplied a missing user ask", err, calls)
	}
}

func TestConfigurationConflictReview(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"replace", "clarify", "invented", "unresolved", "omitted"} {
		t.Run(mode, func(t *testing.T) {
			r, req := configRequestFixture(t)
			req.Inputs["skill"] = "dk-workflows:dk-ci"
			req.Invocation.Instructions = "Replace the old timeout with 52 seconds"
			l := r.Engine.Config
			first, err := l.PrepareOptions("first", "Set timeout to 41", r.Repository, "dk-workflows:dk-ci", value.Map{"timeout_seconds": 41})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.Admit(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			calls := 0
			r.Engine.Worker = workerFunc(func(_ context.Context, child Request) (Outcome, error) {
				calls++
				if calls == 1 {
					return complete(child, value.Map{"kind": "propose", "summary": "Change timeout", "scope": "repository", "options": value.Map{"timeout_seconds": 52}}), nil
				}
				preview := value.Obj(child.Inputs["review"])
				if !child.configurationOnly || len(value.List(preview["candidates"])) != 1 || len(value.List(preview["decisions"])) != 1 {
					return Outcome{}, errors.New("missing conflict context")
				}
				old := value.Obj(value.List(preview["candidates"])[0])
				next := value.Obj(value.List(preview["decisions"])[0])
				if mode == "clarify" {
					return complete(child, value.Map{"kind": "clarify", "summary": "Replace or retain the timeout?"}), nil
				}
				rel := value.Map{"request": old["request"], "decision": old["id"], "new_decision": next["id"], "choice": "replace", "evidence": req.Invocation.Instructions}
				report := value.Map{"kind": "review", "summary": "Reviewed timeout replacement", "relations": []any{rel}, "reviewed": []any{value.String(old["request"]) + "/" + value.String(old["id"])}}
				switch mode {
				case "invented":
					rel["evidence"] = "A statement the user never made"
				case "unresolved":
					report["unresolved"] = []any{"Which setting?"}
				case "omitted":
					report["reviewed"] = []any{}
				}
				return complete(child, report), nil
			})
			out, err := r.Engine.Execute(t.Context(), req)
			if calls != 2 || out.Complete {
				t.Fatal(out, calls)
			}
			if mode == "clarify" {
				if err != nil || out.Report["kind"] != "clarify" || out.Report["admission"] != nil {
					t.Fatal(out, err)
				}
			} else if mode == "replace" {
				if err != nil {
					t.Fatal(err)
				}
				a, err := config.DecodeAdmission(out.Report["admission"])
				if err != nil || a.Review == nil || len(a.Review.Relations) != 1 {
					t.Fatal(a, err)
				}
				if _, err = l.Admit(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("invalid conflict resolution accepted", out)
			}
		})
	}
}

func TestPreferenceRequestAcrossRestart(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	ctx := t.Context()
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/o/r.git"}, {"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial"}} {
		if _, err := tasks.ControllerGit(ctx, f.directory, "", nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	instructions := filepath.Join(f.directory, "AGENTS.md")
	if err := os.WriteFile(instructions, []byte("Keep errors clear."), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := preferences.New(f.loc, f.directory, "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	apply := func(id, dir string, input value.Map, remove bool) error {
		result, err := plugin.CommitPreferenceRequest(ctx, f.loader, id, dir, store, input, remove)
		if err == nil {
			confirmation := value.Obj(result["confirmation"])
			if remove && !value.Equal(confirmation["removed"], []any{"one"}) || !remove && !strings.Contains(value.String(confirmation["markdown"]), "Use explicit errors") {
				t.Fatal(confirmation)
			}
		}
		return err
	}
	for _, remove := range []bool{false, true} {
		ask := "Use explicit errors"
		changes := value.Map{"upsert": []any{value.Map{"id": "one", "owner": value.Map{"type": "user"}, "prompt": ask, "scope": value.Map{"include": []any{value.Map{"type": "directory", "path": "."}}}}}}
		if remove {
			ask = "Remove one"
			changes = value.Map{"remove": []any{"one"}}
		}
		runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
			control, err := tasks.OpenWorkflow(f.loc, id, in.Directory)
			if err != nil {
				return nil, err
			}
			w := f.worker()
			calls := 0
			w.Backend = leafBackend(func(_ context.Context, native agents.Request) (agents.Response, error) {
				report := completionFixtureReport(value.Map{"complete": true, "kind": "propose", "summary": ask, "changes": changes, "findings": []any{}, "evidence": []any{"current"}})
				calls++
				if calls == 2 {
					report["kind"] = "review"
					delete(report, "changes")
					report["reviewed"] = []any{"source:AGENTS.md"}
					report["unresolved"] = []any{}
				}
				b, err := value.Canonical(report)
				return agents.Response{Text: string(b)}, err
			})
			e := &Engine{Config: f.loader, Repository: w.Repository, Lifecycle: control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
				return w.ContinuationCapture(ctx, r, "fixture-external-runtime-contract")
			}}
			runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory, Repository: w.Repository}
			runtime.Bind()
			out, err := e.Execute(ctx, Request{ID: id, Invocation: config.Invocation{Skill: in.Skill, Instructions: in.Request, Options: in.Options}, Inputs: in.Inputs})
			return value.Obj(value.Clone(out)), err
		}
		m := finalManager(t, f.loc, runner)
		accepted, err := m.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-preferences", Request: ask, Directory: f.directory, ReuseContract: "fixture-external-runtime-contract"})
		if err != nil {
			t.Fatal(err)
		}
		id := value.String(accepted["id"])
		row := finalWait(t, m, id)
		finalClose(t, m)
		input := value.Obj(value.Obj(value.Obj(row["result"])["report"])["proposal"])
		if input == nil {
			t.Fatal(row)
		}
		if remove {
			input = value.Map{"revision": 1, "ids": []any{"one"}}
		}
		bad := value.Clone(input).(value.Map)
		if remove {
			bad["ids"] = []any{"other"}
		} else {
			delete(bad, "review")
		}
		if apply(id, f.directory, bad, remove) == nil || apply(id, t.TempDir(), input, remove) == nil {
			t.Fatal("accepted unrelated proposal or checkout")
		}
		if err := os.WriteFile(instructions, []byte("New rules"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := apply(id, f.directory, input, remove); err == nil || !strings.Contains(err.Error(), "guidance changed") {
			t.Fatal("stale guidance", err)
		}
		if err := os.WriteFile(instructions, []byte("Keep errors clear."), 0600); err != nil {
			t.Fatal(err)
		}
		if err := apply(id, f.directory, input, remove); err != nil {
			t.Fatal(err)
		}
		if err := apply(id, f.directory, input, remove); err != nil {
			t.Fatal("replay", err)
		}
		_, err = store.Show("one")
		if (err != nil) != remove {
			t.Fatal(remove, err)
		}
	}
}

func TestTransientConfigurationSections(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"inspect", "propose", "clarify", "drift", "missing"} {
		t.Run(mode, func(t *testing.T) {
			r, req := configRequestFixture(t)
			r.Directory = t.TempDir()
			req.Inputs["inspect_only"] = true
			req.Inputs["sections"] = []any{"completion", "drafting"}
			calls := 0
			worker := &SDKWorker{Provider: agents.Codex, Directory: r.Directory, Config: r.Engine.Config, Repository: r.Repository}
			worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				calls++
				if len(native.Agent.Tools) != 0 || !strings.Contains(native.Prompt, "default-completion.md") || !strings.Contains(native.Prompt, req.Invocation.Instructions) {
					t.Fatal("invalid read-only assignment")
				}
				if mode == "drift" {
					root, _ := r.Locations.Path("completion")
					if err := storage.Atomic(filepath.Join(root, "user.txt"), []byte("new")); err != nil {
						t.Fatal(err)
					}
				}
				kind := mode
				if mode == "drift" {
					kind = "inspect"
				}
				report := completionFixtureReport(value.Map{"kind": kind, "summary": "Effective drafting", "complete": true, "findings": []any{}, "evidence": []any{"snapshot"}})
				raw, _ := value.Canonical(report)
				return agents.Response{Text: string(raw)}, nil
			})
			if mode != "missing" {
				r.Engine.Worker = worker
			}
			result, err := r.Engine.Execute(t.Context(), req)
			switch mode {
			case "inspect":
				if err != nil || calls != 1 || !result.Complete || len(value.Obj(value.Obj(result.Report["current"])["domains"])) != 2 {
					t.Fatal(result, err)
				}
			case "clarify":
				if err != nil || result.Complete || result.Report["kind"] != "clarify" || result.Report["configuration_question"] != nil {
					t.Fatal(result, err)
				}
			default:
				if err == nil && result.Complete || result.Report["admission"] != nil {
					t.Fatal(result, err)
				}
			}
			root, _ := r.Locations.Path("tasks")
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatal("created history", err)
			}
		})
	}
}
