package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func developCommand(ctx context.Context, args []string, out, diagnostics io.Writer, loc storage.Locations) error {
	op := "start"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		op, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("develop "+op, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	input := flags.String("input", "", "original plugin request JSON (skill defaults to dk-develop)")
	id := flags.String("id", "", "retained development request ID")
	directory := flags.String("directory", "", "absolute checkout filter for list")
	repository := flags.String("repository", "", "explicit canonical binding for an originless request")
	before := flags.String("before", "", "previous next_before listing cursor")
	admissionKey := flags.String("admission-key", "", "caller intent key filter for list")
	pr := flags.String("pr", "", "actual canonical PR URL for local association")
	retry := flags.Bool("retry", false, "explicit continuation retry")
	recoverID := flags.String("recover", "", "matching native recovery claim")
	runtimeDir := flags.String("runtime", filepath.Join(loc.Home, ".local", "share", "dk-workflows-go", "native"), "private native runtime")
	provider := flags.String("provider", "codex", "native provider")
	model := flags.String("model", "", "explicit native model or saved agent model")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected develop arguments")
	}
	allowed := map[string]map[string]bool{
		"answer": {"id": true, "input": true},
		"start":  {"input": true}, "status": {"id": true}, "wait": {"id": true}, "resume": {"id": true, "retry": true, "recover": true}, "cancel": {"id": true}, "list": {"directory": true, "admission-key": true, "before": true}, "link": {"id": true, "pr": true, "repository": true},
	}
	for _, op := range []string{"start", "resume"} {
		for _, key := range []string{"runtime", "provider", "model"} {
			allowed[op][key] = true
		}
	}
	if allowed[op] == nil {
		return errors.New("develop [start|status|wait|answer|resume|cancel|list|link]")
	}
	var flagErr error
	flags.Visit(func(f *flag.Flag) {
		if !allowed[op][f.Name] {
			flagErr = errors.New("flag --" + f.Name + " is not valid for develop " + op)
		}
	})
	if flagErr != nil {
		return flagErr
	}
	if (op == "start" || op == "resume") && (!filepath.IsAbs(*runtimeDir) || (*provider != "codex" && *provider != "claude")) {
		return errors.New("develop native execution requires an absolute runtime and provider codex or claude")
	}
	manager, err := plugin.New(ctx, loc, func(context.Context, string, plugin.Input) (value.Map, error) {
		return nil, errors.New("develop never delegates unavailable controllers to a model")
	})
	if err != nil {
		return err
	}
	defer func() {
		grace, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = manager.Close(grace)
	}()
	manager.DevelopmentRunner = workflowRunner(loc, *runtimeDir, *provider, *model, 4)
	if op != "start" && op != "list" {
		retained, statusErr := manager.StatusContext(ctx, *id)
		if statusErr != nil {
			return statusErr
		}
		if retained["skill"] != config.DevelopSkill && !((op == "status" || op == "wait") && retained["admission_status"] != nil) {
			return errors.New("id does not identify a development request")
		}
	}
	var result value.Map
	switch op {
	case "start":
		if *input == "" {
			return errors.New("develop requires --input original request JSON; reconcile uncertain admission using develop list/status")
		}
		raw, readErr := os.ReadFile(*input)
		if readErr != nil {
			return readErr
		}
		if len(raw) > 2<<20 {
			return errors.New("development input exceeds 2 MiB")
		}
		var in plugin.Input
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&in); err != nil {
			return err
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			return errors.New("extra development input")
		}
		if in.Skill == "" {
			in.Skill = config.DevelopSkill
		}
		if in.Skill != config.DevelopSkill && in.Skill != "dk-workflows-go:dk-develop" {
			return errors.New("develop requires dk-develop skill")
		}
		result, err = manager.Start(ctx, in)
	case "status":
		result, err = manager.StatusContext(ctx, *id)
	case "wait":
		result, err = manager.Wait(ctx, *id, 20*time.Second)
	case "answer":
		raw, _, readErr := storage.ReadRegular(*input, policies.MaxAnswerBytes)
		if readErr != nil {
			return readErr
		}
		answer, decodeErr := value.Object(raw)
		if decodeErr != nil {
			return decodeErr
		}
		var a policies.Answer
		if err = policies.Decode(answer, &a); err != nil {
			return err
		}
		result, err = manager.Answer(ctx, *id, a)
	case "resume":
		result, err = manager.Resume(ctx, *id, tasks.Continuation{Retry: *retry, Recover: *recoverID})
	case "cancel":
		result, err = manager.CancelContext(ctx, *id)
	case "list":
		rows, next, listErr := manager.ListPageContext(ctx, *directory, *admissionKey, *before)
		developmentRows := []value.Map{}
		for _, row := range rows {
			if row["skill"] == config.DevelopSkill || row["admission_status"] != nil {
				developmentRows = append(developmentRows, row)
			}
		}
		result, err = value.Map{"runs": developmentRows, "next_before": next}, listErr
	case "link":
		result, err = manager.LinkDevelopmentPRToRepository(ctx, *id, *pr, *repository)
	default:
		return errors.New("develop [start|status|wait|answer|resume|cancel|list|link]")
	}
	if err != nil {
		return err
	}
	// Wait for the prerequisite's durable disposition before closing this
	// one-shot manager. Missing implementation/draft controllers remain explicit.
	if op == "start" || op == "resume" {
		for result["state"] == "queued" || result["state"] == "running" {
			result, err = manager.Wait(ctx, value.String(result["id"]), 20*time.Second)
			if err != nil {
				return err
			}
		}
	}
	return emit(out, result)
}
