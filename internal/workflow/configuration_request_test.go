package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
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
			if mode == "preference" {
				req.Invocation.Skill = "dk-workflows:dk-preferences"
				req.Invocation.Instructions = "Use explicit errors"
				delete(req.Inputs, "skill")
			}
			r.Engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				if child.Inputs["original_ask"] != req.Invocation.Instructions || child.Role != config.DefaultRole(req.Invocation.Skill) {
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
