package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

func skillCommand(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	f.SetOutput(log)
	skill := f.String("skill", "", "fully qualified skill")
	options := f.String("options", "", "invocation-local options JSON")
	dir := f.String("directory", ".", "checkout directory")
	repo := f.String("repository", "", "repository identity")
	parent := f.String("upstream", "", "upstream repository")
	pr := f.String("pr", "", "PR URL")
	var workflow, kind string
	var resolved bool
	if action == "skill-plan" {
		f.StringVar(&kind, "kind", "", "tasks, finalizers or reviewers")
		f.StringVar(&workflow, "workflow", "", "owning workflow selector JSON")
		f.BoolVar(&resolved, "resolved", false, "include resolved invocations and option sources")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *skill == "" {
		return errors.New("skill inspection requires --skill and no positional arguments")
	}
	opts, err := read(*options)
	if err != nil {
		return err
	}
	repository, upstream, err := github.RepositoryContext(ctx, *dir, *repo, *pr, *parent)
	if err != nil {
		return err
	}
	loader := config.Loader{Locations: loc}
	if action == "skill-show" {
		settings, err := loader.Effective(*skill, repository, upstream, opts)
		if err != nil {
			return err
		}
		return emit(out, settings)
	}
	var selector any
	if workflow != "" {
		selector, err = read(workflow)
		if err != nil {
			return err
		}
	}
	report, err := tasks.SkillPlan(loader, repository, upstream, *skill, kind, opts, selector, resolved)
	if err != nil {
		return err
	}
	return emit(out, report)
}
