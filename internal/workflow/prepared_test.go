package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type preparationBackend struct {
	starts, calls int
	prompt        string
	config        agents.AgentConfig
}

func (b *preparationBackend) Start(context.Context, agents.Request) error {
	b.starts++
	return nil
}
func (b *preparationBackend) Run(_ context.Context, request agents.Request, _ func(agents.Event)) (agents.Response, error) {
	b.calls++
	b.prompt, b.config = request.Prompt, request.Agent
	return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[]}`}, nil
}

func TestPreparedRequestMatchesActualSubmissionWithoutStartingNativeWork(t *testing.T) {
	t.Parallel()
	backend := &preparationBackend{}
	worker := &SDKWorker{Backend: backend, Provider: agents.Codex, Model: "gpt-fixture", Directory: t.TempDir()}
	request := Request{ID: "fixture", Role: "reviewer", Inputs: value.Map{"source": "pinned"}, Invocation: config.Invocation{Instructions: "Review", Options: value.Map{}}}
	cfg, prompt, err := worker.Prepare(context.Background(), request)
	if err != nil || backend.starts != 0 || backend.calls != 0 {
		t.Fatal("Prepare started native work", err, backend)
	}
	observed := false
	worker.OnPrepared = func(got Request, prepared agents.AgentConfig, text string) error {
		observed = true
		if !value.Equal(got, request) || !value.Equal(prepared, cfg) || text != prompt || backend.starts != 0 || backend.calls != 0 {
			t.Fatal("observer differs from prepared request or ran after native start")
		}
		return nil
	}
	out, err := worker.Execute(context.Background(), request)
	if err != nil || !out.Complete || !observed || backend.starts != 1 || backend.calls != 1 || prompt != backend.prompt || !value.Equal(cfg, backend.config) {
		t.Fatal(out, err, backend)
	}
}

func TestPreparedObserverFailurePreventsNativeInitialization(t *testing.T) {
	t.Parallel()
	backend := &preparationBackend{}
	worker := &SDKWorker{Backend: backend, Provider: agents.Codex, OnPrepared: func(Request, agents.AgentConfig, string) error { return errors.New("contract persistence failed") }}
	if _, err := worker.Execute(context.Background(), Request{ID: "fixture", Role: "reviewer"}); err == nil || backend.starts != 0 || backend.calls != 0 {
		t.Fatal(err, backend)
	}
}
