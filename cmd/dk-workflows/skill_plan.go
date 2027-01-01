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
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func skillCommand(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	f.SetOutput(log)
	var skill, options, process string
	var expanded bool
	var scope string
	var sections []string
	if action == "show" {
		f.StringVar(&scope, "scope", "effective", "section scope (user, repo or effective)")
		f.Func("section", "effective settings section (repeatable)", func(name string) error { sections = append(sections, name); return nil })
		f.BoolVar(&expanded, "expanded", false, "include built-in process defaults")
	} else if action == "preflight" {
		f.StringVar(&process, "process", "", "named process")
	} else {
		f.StringVar(&skill, "skill", "", "fully qualified skill")
		f.StringVar(&options, "options", "", "invocation-local options JSON")
	}
	dir := f.String("directory", ".", "checkout directory")
	repo := f.String("repository", "", "repository identity")
	parent := f.String("upstream", "", "upstream repository")
	pr := f.String("pr", "", "PR URL")
	var workflow, kind, stage, available, capabilities, native string
	var resolved bool
	if action == "skill-preflight" || action == "preflight" {
		if action == "skill-preflight" {
			f.StringVar(&stage, "stage", "", "alternatives, review or finalizers")
			f.StringVar(&workflow, "workflow", "", "owning workflow selector JSON")
		}
		f.StringVar(&available, "available", "", "available skill names JSON array")
		f.StringVar(&capabilities, "capabilities", "", "host capabilities JSON")
		f.StringVar(&native, "native-reviews", "", "native review contracts JSON")
	}
	if action == "skill-plan" {
		f.StringVar(&kind, "kind", "", "tasks, finalizers or reviewers")
		f.StringVar(&workflow, "workflow", "", "owning workflow selector JSON")
		f.BoolVar(&resolved, "resolved", false, "include resolved invocations and option sources")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || action != "show" && action != "preflight" && skill == "" {
		return errors.New("skill inspection requires --skill and no positional arguments")
	}
	opts, err := read(options)
	if err != nil {
		return err
	}
	repository, upstream, err := github.RepositoryContext(ctx, *dir, *repo, *pr, *parent)
	if err != nil {
		return err
	}
	loader := config.Loader{Locations: loc}
	if action == "show" {
		if len(sections) > 0 {
			if expanded {
				return errors.New("selected sections already include effective settings")
			}
			result, err := loader.Sections(ctx, *dir, repository, upstream, *pr, scope, sections)
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		if scope != "effective" {
			return errors.New("scoped inspection requires --section")
		}
		result, err := loader.WorkflowSettings(repository, upstream, expanded)
		if err != nil {
			return err
		}
		return emit(out, result)
	}
	if action == "skill-show" {
		settings, err := loader.Effective(skill, repository, upstream, opts)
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
	if action == "skill-preflight" || action == "preflight" {
		if available == "" {
			return errors.New("preflight requires --available")
		}
		raw, _, err := storage.ReadRegular(available, 8<<20)
		if err != nil {
			return err
		}
		names, err := value.Decode(raw)
		if err != nil {
			return err
		}
		var calls []any
		if action == "preflight" {
			result, loadErr := loader.WorkflowSettings(repository, upstream, true)
			if loadErr != nil {
				return loadErr
			}
			calls, err = tasks.ProcessCalls(value.Obj(result["settings"]), process)
		} else {
			calls, err = tasks.SkillCalls(loader, repository, upstream, skill, stage, opts, selector)
		}
		if err != nil {
			return err
		}
		input := value.Map{"calls": calls, "available": names}
		for field, path := range map[string]string{"capabilities": capabilities, "native_reviews": native} {
			if path != "" {
				input[field], err = read(path)
				if err != nil {
					return err
				}
			}
		}
		report, err := tasks.InvocationPreflight(input)
		if err != nil {
			return err
		}
		return emit(out, report)
	}
	report, err := tasks.SkillPlan(loader, repository, upstream, skill, kind, opts, selector, resolved)
	if err != nil {
		return err
	}
	return emit(out, report)
}
