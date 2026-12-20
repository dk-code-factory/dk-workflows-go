//go:build dk_live_fixture

package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestLiveRestrictedClaudeReportRequiresNativeSchemaAndChecklist(t *testing.T) {
	t.Parallel()
	report := completionFixtureReport(value.Map{"complete": true, "summary": "expected sentinel", "findings": []any{}, "evidence": []any{}})
	valid, err := value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	checks := value.List(report["checklist"])
	duplicate := value.Merge(report, value.Map{"checklist": []any{checks[0], checks[0], checks[2], checks[3]}})
	badChecks, err := value.Canonical(duplicate)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, text, wantError string
		structured            json.RawMessage
	}{
		{name: "structured result with commentary", text: "I observed the fixture checks.\n\n" + string(valid), structured: valid},
		{name: "no raw text fallback", text: string(valid), wantError: "invalid structured output"},
		{name: "Go rejects a schema-valid duplicate checklist item", text: string(valid), structured: badChecks, wantError: "unknown or duplicate completion item"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			worker := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: t.TempDir(), Config: config.Loader{Locations: loc}}
			worker.OnResult = worker.RecordResult
			worker.Backend = leafBackend(func(_ context.Context, req agents.Request) (agents.Response, error) {
				prompt, err := value.Object([]byte(req.Prompt))
				if err != nil || value.Obj(prompt["inputs"])["prepared"] != true || !value.Equal(prompt["completion_checklist"], tasks.CompletionChecklist()) {
					return agents.Response{}, errors.New("ordinary leaf preparation and checklist did not reach the SDK")
				}
				if !value.Equal(req.Agent.OutputSchema, liveRestrictedReportSchema()) {
					return agents.Response{}, errors.New("restricted fixture schema did not reach the SDK")
				}
				return agents.Response{Text: tc.text, Structured: tc.structured}, nil
			})
			engine := &Engine{Worker: worker, Config: worker.Config, BeforeLeaf: func(_ context.Context, r Request) (Request, error) {
				r.Inputs = value.Map{"prepared": true}
				return r, nil
			}}
			id := tasks.ID()
			r := &Runtime{Engine: engine}
			if err := r.UseLiveRestrictedClaudeReport(worker, id); err != nil {
				t.Fatal(err)
			}
			request := Request{ID: id, Role: "validation-controller", Invocation: config.Invocation{Role: "validation-controller", Instructions: "Validate the fixture."}}
			out, err := engine.Execute(ctx, request)
			if tc.wantError == "" {
				if err != nil || !out.Complete || !value.Equal(out.Report, report) {
					t.Fatal("schema-valid result did not complete", err, out.Complete)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) || out.Complete {
				t.Fatal("invalid result completed or failed at the wrong boundary", err, out.Complete)
			}
			receipt, err := storage.Read(filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", out.Evidence+".json"))
			result := value.Obj(receipt["result"])
			if err != nil || receipt["assignment"] != id || result["text"] != tc.text {
				t.Fatal("original native text was not retained for the admitted assignment", err)
			}
			if tc.structured != nil {
				structured, err := value.Object(tc.structured)
				if err != nil || !value.Equal(result["structured"], structured) {
					t.Fatal("validated structured output was not retained with the original text", err)
				}
			}
		})
	}
}

func TestLiveRestrictedClaudeReportPreservesLeafAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	id := tasks.ID()
	worker := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture"}
	blocked := errors.New("original leaf admission rejected")
	engine := &Engine{Worker: worker, BeforeLeaf: func(_ context.Context, r Request) (Request, error) {
		if r.Inputs["block"] == true {
			return r, blocked
		}
		return r, nil
	}}
	r := Runtime{Engine: engine}
	if err := r.UseLiveRestrictedClaudeReport(worker, id); err != nil {
		t.Fatal(err)
	}
	request := Request{ID: id, Role: "validation-controller", Invocation: config.Invocation{Role: "validation-controller"}}
	other := request
	other.ID = tasks.ID()
	if out, err := engine.BeforeLeaf(ctx, other); err != nil || out.nativeOutputSchema != nil {
		t.Fatal("unrelated assignment received fixture schema", err)
	}
	denied := request
	denied.Inputs = value.Map{"block": true}
	if out, err := engine.BeforeLeaf(ctx, denied); !errors.Is(err, blocked) || out.nativeOutputSchema != nil {
		t.Fatal("original admission failure did not govern", err)
	}
	for _, unexpected := range []Request{
		{ID: id, Role: "implementation", Invocation: config.Invocation{Role: "implementation"}},
		{ID: id, Role: request.Role, Invocation: config.Invocation{Role: request.Role, Skill: config.ValidationSkill}},
		{ID: id, Role: request.Role, Invocation: config.Invocation{Role: request.Role, Agent: value.Map{"model": "gpt-fixture"}}},
	} {
		if out, err := engine.BeforeLeaf(ctx, unexpected); err == nil || out.nativeOutputSchema != nil {
			t.Fatal("changed fixture assignment obtained structured output")
		}
	}
	r.PR = "https://github.com/fixture/repo/pull/1"
	if err := r.UseLiveRestrictedClaudeReport(worker, id); err == nil {
		t.Fatal("PR-based fixture assignment obtained structured output")
	}
}
