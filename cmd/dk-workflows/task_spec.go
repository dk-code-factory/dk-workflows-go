package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"strconv"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func taskSpecCommand(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("task "+action, flag.ContinueOnError)
	f.SetOutput(log)
	dir := f.String("directory", ".", "checkout directory")
	repo := f.String("repository", "", "repository identity")
	pr := f.String("pr", "", "PR URL")
	var upstream, definition, options, workflow string
	item := value.Map{}
	if action != "finalizer-plan" {
		f.StringVar(&definition, "definition", "", "task definition JSON")
	}
	if action != "spec" {
		f.StringVar(&upstream, "upstream", "", "upstream repository")
		if action != "skill-spec" {
			if action != "invocation-spec" {
				item["process"] = "pr-fix"
			}
			f.Func("process", "named process", func(s string) error { item["process"] = s; return nil })
		}
		if action != "finalizer-plan" {
			f.Func("index", "zero-based position", func(s string) error { i, err := strconv.Atoi(s); item["index"] = i; return err })
		}
	}
	bind := func(key string) { f.Func(key, key+" identifier", func(s string) error { item[key] = s; return nil }) }
	switch action {
	case "skill-spec", "invocation-spec":
		f.Func("kind", "selection kind", func(s string) error { item["selection"] = s; return nil })
		if action == "skill-spec" {
			item["kind"] = "skill"
			bind("skill")
			bind("run")
			f.StringVar(&options, "options", "", "owner options JSON")
			f.StringVar(&workflow, "workflow", "", "workflow selector JSON")
		} else {
			item["kind"] = "invocation"
			item["selection"] = "coordinator"
			bind("task")
		}
	case "finalizer-spec":
		item["kind"] = "finalizer"
		bind("run")
		bind("finalizer")
	case "hook-spec":
		item["kind"] = "hook"
		bind("phase")
		bind("run")
		bind("cycle")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || action != "finalizer-plan" && definition == "" {
		return errors.New("expected --definition and no positional arguments")
	}
	repository, parent, err := github.RepositoryContext(ctx, *dir, *repo, *pr, upstream)
	if err != nil {
		return err
	}
	loader := config.Loader{Locations: loc}
	if action == "finalizer-plan" {
		plan, err := tasks.FinalizerPlan(loader, repository, parent, value.String(item["process"]))
		if err != nil {
			return err
		}
		return emit(out, plan)
	}
	if action != "spec" && parent != "" {
		item["upstream"] = parent
	}
	for key, path := range map[string]string{"definition": definition, "options": options, "workflow": workflow} {
		if path != "" {
			data, err := read(path)
			if err != nil {
				return err
			}
			item[key] = data
		}
	}
	store, err := taskStore(loc, repository, *pr, *dir)
	if err != nil {
		return err
	}
	spec, err := store.InspectSpec(tasks.WithTaskPolicy(ctx, loader, *dir), item)
	if err != nil {
		return err
	}
	return emit(out, spec)
}
