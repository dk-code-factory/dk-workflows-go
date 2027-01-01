package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Inspection uses a fresh native worker without a workflow manager, durable
// lifecycle, managed store or configuration admission.
func nativeInspection(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	defaultRuntime, defaultModel, err := pluginDefaults(loc)
	if err != nil {
		return err
	}
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(log)
	dir := f.String("directory", ".", "checkout")
	repo := f.String("repository", "", "repository identity")
	parent := f.String("upstream", "", "upstream repository")
	pr := f.String("pr", "", "PR URL")
	ask := f.String("ask-file", "", "original question")
	var skill, template, options string
	runtime := f.String("runtime", defaultRuntime, "private SDK runtime")
	provider := f.String("provider", "codex", "native provider")
	model := f.String("model", defaultModel, "native model")
	var sections []any
	if action == "commit draft" {
		f.StringVar(&template, "template", "", "explicit commit template")
		f.StringVar(&options, "options", "", "local message options JSON")
	} else if action == "config inspect" {
		f.StringVar(&skill, "skill", "", "target skill")
		f.Func("section", "selected settings section (repeatable)", func(s string) error { sections = append(sections, s); return nil })
	}
	if err = f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || skill != "" && len(sections) > 0 || !filepath.IsAbs(*runtime) || (*provider != "codex" && *provider != "claude") {
		return errors.New("invalid arguments, expected an absolute runtime and provider codex or claude")
	}
	raw := []byte("Report current repository rules, facts and conflicts.")
	if action != "setup report" || *ask != "" {
		raw, _, err = storage.ReadRegular(*ask, 1<<20)
		if err != nil || !utf8.Valid(raw) || !value.Text(string(raw)) {
			return errors.Join(err, errors.New("original UTF-8 --ask-file required"))
		}
	}
	directory, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if err = storage.OutsideCheckout(*runtime, directory); err != nil {
		return err
	}
	repository, upstream, err := github.RepositoryContext(ctx, directory, *repo, *pr, *parent)
	if err != nil {
		return err
	}
	loader := config.Loader{Locations: loc}
	worker := &workflow.SDKWorker{Backend: &agents.SDKRuntime{Directory: *runtime}, Provider: agents.Provider(*provider), Model: *model, Directory: directory, Concurrency: 1, Config: loader, Repository: repository, Upstream: upstream}
	engine := workflow.Engine{Config: loader, Repository: repository, Upstream: upstream, Worker: worker, Concurrency: 1}
	controller := workflow.Runtime{Engine: &engine, Locations: loc, Directory: directory, Repository: repository, PR: *pr}
	if action == "setup report" {
		result, err := controller.OnboardReport(ctx, string(raw))
		if err != nil {
			return err
		}
		return emit(out, result)
	}
	if action == "commit draft" {
		worker.Tools = workflow.DraftTools
		opts, err := read(options)
		if err != nil {
			return err
		}
		result, err := controller.DraftMessage(ctx, string(raw), template, opts)
		if err != nil {
			return err
		}
		return emit(out, result)
	}
	controller.Bind()
	inputs := value.Map{"action": "request", "inspect_only": true}
	if len(sections) > 0 {
		inputs["sections"] = sections
	}
	if skill != "" {
		inputs["skill"] = skill
	}
	result, err := engine.Execute(ctx, workflow.Request{ID: "inspect", Invocation: config.Invocation{Skill: "dk-workflows:dk-config", Instructions: string(raw)}, Inputs: inputs})
	if err != nil {
		return err
	}
	if !result.Complete && result.Report["kind"] != "clarify" {
		return errors.New("configuration inspection incomplete")
	}
	return emit(out, result.Report)
}
