package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestFeedbackReplyPolicyAndSDKBoundary(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			const extra = "EXTRA_REPLY_ASSIGNMENT_SENTINEL"
			const replacement = "COMPLETE_REPLY_REPLACEMENT_SENTINEL"
			const suppressed = "SUPPRESSED_REPLY_PROMPT_SENTINEL"
			const repoGuidance = "REPOSITORY_WORDING_SENTINEL"
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "AGENTS.md"), []byte(repoGuidance+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
			r := Runtime{Engine: &Engine{Config: loader}, Repository: "github.com/o/r"}
			options := value.Map{"reply_prompt": suppressed}
			behavior := value.Map{"default": value.Map{"override": replacement}}
			policy, err := r.feedbackPolicy("dk-workflows:dk-pr-feedback-reply", options, behavior, extra)
			if err != nil || policy["additional_instructions"] != extra || policy["reply_instructions"] != replacement {
				t.Fatal(policy, err)
			}
			worker := SDKWorker{Provider: provider, Config: loader, Directory: directory, Repository: r.Repository}
			request := Request{ID: "reply", Role: "feedback-assessor", feedbackSemantic: true, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-reply", Instructions: extra, Options: options, Behavior: behavior}, Inputs: value.Map{"feedback_policy": policy, "feedback_item": value.Map{"id": "comments:101"}}}
			cfg, prompt, err := worker.Prepare(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := value.Object([]byte(prompt[strings.IndexByte(prompt, '{'):]))
			setup, marshalErr := json.Marshal(payload["repository_setup"])
			if err != nil || marshalErr != nil || payload["skill"] != request.Invocation.Skill || !strings.Contains(cfg.Instructions, extra) || strings.Contains(cfg.Instructions, suppressed) || strings.Contains(string(setup), repoGuidance) {
				t.Fatal("reply scope or selected wording changed", payload, cfg.Instructions, err, marshalErr)
			}
		})
	}
}

func TestFeedbackRequiredCapabilityBlocksWorker(t *testing.T) {
	t.Parallel()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	path, err := loader.ScopePath("github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "reply-connector", "kind": "capability", "required": true, "skills": []any{"dk-workflows:dk-pr-feedback-reply"}}}}}}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	worker := SDKWorker{Provider: agents.Codex, Config: loader, Directory: t.TempDir(), Repository: "github.com/o/r", Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls.Add(1)
		return agents.Response{}, errors.New("must not execute")
	})}
	out, err := worker.Execute(context.Background(), Request{ID: "reply", Role: "feedback-assessor", feedbackSemantic: true, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-reply"}})
	if err == nil || !strings.Contains(err.Error(), "reply-connector") || out.Complete || calls.Load() != 0 {
		t.Fatal("unavailable reply capability reached worker", out, err, calls.Load())
	}
}
