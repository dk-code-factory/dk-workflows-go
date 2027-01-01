package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strconv"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func pluginCommand(ctx context.Context, args []string, input io.Reader, out, diagnostics io.Writer, loc storage.Locations) error {
	if len(args) == 0 || args[0] != "serve" {
		return errors.New("usage: dk-workflows plugin serve [--provider codex|claude] [--runtime DIRECTORY] [--model MODEL] [--concurrency N]")
	}
	flags := flag.NewFlagSet("plugin serve", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	defaultRuntime, defaultModel, err := pluginDefaults(loc)
	if err != nil {
		return err
	}
	runtimeDir := flags.String("runtime", defaultRuntime, "private SDK runtime; defaults to DK_WORKFLOWS_RUNTIME or the XDG data root")
	provider := flags.String("provider", "codex", "default native provider: codex or claude")
	model := flags.String("model", defaultModel, "explicit native model; otherwise use saved workflow configuration")
	concurrency := flags.Int("concurrency", 4, "native leaf concurrency within the active workflow")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *runtimeDir == "" || !filepath.IsAbs(*runtimeDir) || (*provider != "codex" && *provider != "claude") || *concurrency < 1 || *concurrency > 64 {
		return errors.New("plugin serve requires an absolute runtime, provider codex|claude and concurrency 1..64")
	}
	runner := workflowRunner(loc, *runtimeDir, *provider, *model, *concurrency)
	manager, err := plugin.New(ctx, loc, runner)
	if err != nil {
		return err
	}
	manager.DevelopmentRunner = runner
	manager.CheckAdmission = validateLiveExerciseAdmission
	manager.ReadDecisions = func(ctx context.Context, name string, raw json.RawMessage) (value.Map, error) {
		base := &workflow.SDKWorker{Backend: &agents.SDKRuntime{Directory: *runtimeDir}, Provider: agents.Provider(*provider), Model: *model, Config: config.Loader{Locations: loc}}
		return workflow.ReadDecisionTool(ctx, loc, base, name, raw)
	}
	return plugin.Serve(ctx, input, out, manager)
}

func workflowRunner(loc storage.Locations, runtimeDir, provider, model string, concurrency int) plugin.Runner {
	return func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		configuredAgent := in.Agent
		semanticDevelopment := in.SelectedDevelopment != nil && !plugin.DevelopmentSetupBlocksWork(ctx)
		if semanticDevelopment {
			call, err := (config.Loader{Locations: loc}).Configured(config.Invocation{Skill: "dk-workflows:dk-issue-alternatives", Agent: in.Agent, Required: true}, in.SelectedDevelopment.Repository, in.SelectedDevelopment.Upstream)
			if err != nil {
				return nil, err
			}
			configuredAgent = call.Agent
		}
		if semanticDevelopment && model == "" && value.String(configuredAgent["model"]) == "" {
			w, err := tasks.OpenWorkflow(loc, id, in.Directory)
			if err != nil {
				return nil, err
			}
			if err = w.Transition(ctx, "blocked"); err != nil {
				return nil, err
			}
			return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked", "request_id": id, "pr": in.LinkedPR, "prerequisite": "native-model", "reason": "issue alternatives require an explicit native model and prepared runtime"}}, nil
		}
		root, err := loc.Path("tasks")
		if err != nil {
			return nil, err
		}
		requestFile := filepath.Join(root, "plugin-runs", id, "request.json")
		request := value.Map{"id": id, "invocation": value.Map{"skill": in.Skill, "instructions": in.Request, "options": in.Options}, "inputs": in.Inputs, "retained_workflow": true}
		if in.Integrations != nil {
			value.Obj(request["invocation"])["integrations"] = in.Integrations
		}
		if in.SelectedPolicies != nil {
			request["decision_policy_profile"] = in.SelectedPolicies
		}
		if in.Validation != nil {
			request["validation"] = in.Validation
		}
		if in.SelectedValidation != nil {
			request["validation_profile"] = in.SelectedValidation
		}
		if in.ManagedWorkspace {
			request["managed_workspace"] = value.Map{"source": in.WorkspaceSource, "identity": in.WorkspaceIdentity}
		}
		if len(in.Agent) > 0 {
			value.Obj(request["invocation"])["agent"] = in.Agent
		}
		if err = storage.Write(requestFile, request); err != nil {
			return nil, err
		}
		argv := []string{"run", "--input", requestFile, "--runtime", runtimeDir, "--provider", provider, "--directory", in.Directory, "--run", id, "--cycle", id, "--concurrency", strconv.Itoa(concurrency)}
		if in.SelectedDevelopment != nil {
			argv = append(argv, "--repository", in.SelectedDevelopment.Repository)
			if in.SelectedDevelopment.Upstream != "" {
				argv = append(argv, "--upstream", in.SelectedDevelopment.Upstream)
			}
		}
		if in.PR != "" {
			argv = append(argv, "--pr", in.PR)
		}
		if in.ReuseContract != "" {
			argv = append(argv, "--reuse-contract", in.ReuseContract)
		}
		if model != "" {
			argv = append(argv, "--model", model)
		}
		continuation := tasks.Continued(ctx)
		if continuation.Retry {
			argv = append(argv, "--retry")
		}
		if continuation.Recover != "" {
			argv = append(argv, "--recover", continuation.Recover)
		}
		var result, diag bytes.Buffer
		err = command(ctx, argv, &result, &diag, loc)
		var normalized value.Map
		if result.Len() > 0 {
			var decodeErr error
			normalized, decodeErr = value.Object(result.Bytes())
			if decodeErr != nil {
				return nil, errors.Join(err, errors.New("runner returned invalid JSON"))
			}
		}
		return normalized, err
	}
}

func pluginDefaults(loc storage.Locations) (string, string, error) {
	env := func(key string) string {
		if loc.Env != nil {
			return loc.Env(key)
		}
		return ""
	}
	defaultRuntime := env("DK_WORKFLOWS_RUNTIME")
	if defaultRuntime == "" {
		base := env("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(loc.Home, ".local", "share")
		}
		if !filepath.IsAbs(base) {
			return "", "", errors.New("XDG_DATA_HOME must be absolute")
		}
		defaultRuntime = filepath.Join(base, "dk-workflows-go", "native")
	}
	return defaultRuntime, env("DK_WORKFLOWS_MODEL"), nil
}
