package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func configRequestCommand(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	defaultRuntime, defaultModel, err := pluginDefaults(loc)
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	f.SetOutput(log)
	var id, input, ask, skill, reason string
	var filter plugin.ConfigurationFilter
	var section string
	var settle bool
	if action != "start" && action != "list" {
		f.StringVar(&id, "request-id", "", "configuration workflow ID")
	}
	switch action {
	case "start":
		f.BoolVar(&settle, "apply-settled", false, "authorize application after all required clarifications")
		f.StringVar(&ask, "ask-file", "", "original user request text")
		f.StringVar(&skill, "skill", "", "optional target skill")
	case "apply", "answer":
		f.StringVar(&input, "input", "", "original admission or sourced answer JSON")
	case "cancel":
		f.StringVar(&reason, "reason", "", "cancellation reason")
	case "list":
		f.StringVar(&filter.Before, "before", "", "previous next_before cursor")
		f.StringVar(&filter.State, "state", "", "workflow state")
		f.IntVar(&filter.Limit, "limit", 20, "maximum listed requests (1..100)")
	case "status":
		f.StringVar(&section, "section", "status", "status, context, ask, admission or question")
	case "resume":
	default:
		return errors.New("config request start, list, status, answer, resume, apply or cancel")
	}
	dir := f.String("directory", ".", "original checkout")
	pr := f.String("pr", "", "original PR URL")
	runtime := f.String("runtime", defaultRuntime, "original private SDK runtime")
	provider := f.String("provider", "codex", "original native provider")
	model := f.String("model", defaultModel, "original native model")
	if err = f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || action != "start" && action != "list" && id == "" || !filepath.IsAbs(*runtime) || (*provider != "codex" && *provider != "claude") {
		return errors.New("expected a workflow ID for existing requests, absolute runtime and provider codex or claude")
	}
	absolute, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	m, err := plugin.New(ctx, loc, workflowRunner(loc, *runtime, *provider, *model, 1))
	if err != nil {
		return err
	}
	defer func() {
		grace, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.Close(grace)
	}()
	var result value.Map
	var answer policies.Answer
	switch action {
	case "list":
		filter.PR = *pr
		result, err = m.ListConfiguration(ctx, absolute, filter)
	case "status":
		switch section {
		case "status", "context", "ask", "admission", "question":
			result, err = m.ConfigurationControl(ctx, id, absolute, *pr, section, answer, "")
		default:
			return errors.New("invalid configuration request section")
		}
	case "start":
		raw, _, e := storage.ReadRegular(ask, 1<<20)
		if e != nil || !utf8.Valid(raw) || !value.Text(string(raw)) {
			return errors.Join(e, errors.New("original UTF-8 --ask-file required"))
		}
		in := plugin.Input{Skill: "dk-workflows:dk-config", Directory: absolute, PR: *pr, Request: string(raw), Inputs: value.Map{}}
		if skill != "" {
			in.Inputs["skill"] = skill
		}
		if settle {
			in.Inputs["apply_settled"] = true
		}
		result, err = m.Start(ctx, in)
		id = value.String(result["id"])
	case "apply":
		admission, e := read(input)
		if e != nil {
			return e
		}
		result, err = m.ApplyConfiguration(ctx, id, absolute, *pr, admission)
	default:
		if action == "answer" {
			raw, _, e := storage.ReadRegular(input, policies.MaxAnswerBytes)
			if e != nil {
				return e
			}
			answer, e = decodeDecisionAnswer(raw)
			if e != nil {
				return e
			}
		}
		result, err = m.ConfigurationControl(ctx, id, absolute, *pr, action, answer, reason)
	}
	for action != "status" && err == nil && (result["state"] == "queued" || result["state"] == "running") {
		result, err = m.Wait(ctx, id, 20*time.Second)
	}
	if err != nil {
		return err
	}
	if err = emit(out, result); err != nil {
		return err
	}
	if action == "apply" && result["state"] != "succeeded" || (action == "resume" || action == "start") && result["state"] == "failed" {
		return errors.New("configuration did not complete, inspect the retained workflow")
	}
	return nil
}
