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

func commitPolicyCommand(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	if len(args) == 0 {
		return errors.New("commit policy requires show, spec, handoff or verify")
	}
	action := args[0]
	flags := flag.NewFlagSet("commit policy "+action, flag.ContinueOnError)
	flags.SetOutput(log)
	p := tasks.CommitPolicy{Loader: config.Loader{Locations: loc}}
	flags.StringVar(&p.Repository, "repository", "", "canonical repository")
	flags.StringVar(&p.PR, "pr", "", "canonical pull request URL")
	flags.StringVar(&p.Upstream, "upstream", "", "upstream repository")
	flags.StringVar(&p.Directory, "cwd", ".", "base for relative definition paths")
	options := flags.String("options", "", "invocation-local commit split options")
	var input, extra, scope string
	switch action {
	case "show":
		flags.StringVar(&scope, "scope", "effective", "effective, repo or user")
	case "spec", "verify":
		flags.StringVar(&input, "definition", "", "original assignment JSON")
		if action == "verify" {
			flags.StringVar(&extra, "handoff", "", "handoff JSON")
		}
	case "handoff":
		flags.StringVar(&input, "spec", "", "captured policy spec")
		flags.StringVar(&extra, "report", "", "native provider report")
	default:
		return errors.New("unknown commit policy action")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || p.Repository == "" || action != "show" && (p.PR == "" || input == "") || action == "verify" && extra == "" {
		return errors.New("repository, PR and action-specific input files required")
	}
	var err error
	p.Repository, p.Upstream, err = github.RepositoryContext(ctx, p.Directory, p.Repository, p.PR, p.Upstream)
	if err != nil {
		return err
	}
	if *options != "" {
		p.Options, err = storage.Read(*options)
		if err != nil {
			return err
		}
	}
	if action == "show" {
		selected, err := p.Loader.CommitPolicy(p.Repository, p.Upstream, scope, p.Options)
		if err != nil {
			return err
		}
		return emit(out, selected)
	}
	first, err := storage.Read(input)
	if err != nil {
		return err
	}
	var second, result value.Map
	if extra != "" {
		second, err = storage.Read(extra)
		if err != nil {
			return err
		}
	}
	switch action {
	case "spec":
		result, err = p.Spec(ctx, first)
	case "handoff":
		result, err = p.Handoff(ctx, first, second)
	case "verify":
		result, err = p.Verify(ctx, first, second)
	}
	if err != nil {
		return err
	}
	return emit(out, result)
}
