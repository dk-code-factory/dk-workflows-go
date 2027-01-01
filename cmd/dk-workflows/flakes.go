package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func flakesCommand(ctx context.Context, args []string, out, diagnostics io.Writer, loc storage.Locations) error {
	if len(args) == 0 {
		return errors.New("ci flakes requires status, list, sync, show or discover")
	}
	action := args[0]
	flags := flag.NewFlagSet("ci flakes "+action, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var repo, dir string
	flags.StringVar(&repo, "repo", "", "host/owner/repository")
	flags.StringVar(&repo, "repository", "", "host/owner/repository")
	flags.StringVar(&dir, "cwd", ".", "checkout directory")
	flags.StringVar(&dir, "directory", ".", "checkout directory")
	upstream := flags.String("upstream", "", "upstream configuration identity")
	opts := flags.String("options", "", "invocation settings JSON")
	compact := flags.Bool("compact", false, "summarize candidates and omit proof history")
	offset := flags.Int("offset", 0, "compact result offset")
	limit := flags.Int("limit", 20, "compact page size")
	var history bool
	if action == "list" || action == "show" {
		flags.BoolVar(&history, "history", false, "include named observations")
	}
	target := value.Map{}
	if action == "show" {
		for _, key := range []string{"workflow", "job", "test", "signature"} {
			flags.Func(key, "exact "+key, func(v string) error { target[key] = v; return nil })
		}
	}
	var file string
	overrides := map[string]*int{}
	fields := map[string]string{"days": "lookback_days", "max-runs": "max_runs", "max-issues": "max_issues"}
	if action == "discover" {
		flags.StringVar(&file, "targets", "", "exact test contexts JSON list")
		for name, key := range fields {
			overrides[name] = flags.Int(name, 0, key)
		}
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *offset < 0 || *limit < 1 || *limit > 100 {
		return errors.New("expected flags with nonnegative offset and limit 1..100")
	}
	subject, err := tasks.RepositoryIdentity(repo)
	if err != nil {
		return err
	}
	repo = value.String(subject["repository"])
	options, err := read(*opts)
	if err != nil {
		return err
	}
	flags.Visit(func(f *flag.Flag) {
		if v := overrides[f.Name]; v != nil {
			options[fields[f.Name]] = *v
		}
	})
	var targets []value.Map
	if action == "show" {
		targets = []value.Map{target}
	}
	if file != "" {
		data, _, err := storage.ReadRegular(file, 1<<20)
		if err != nil {
			return err
		}
		decoded, err := value.Decode(data)
		if err != nil || len(value.List(decoded)) == 0 {
			return errors.New("nonempty JSON targets list required")
		}
		for _, raw := range value.List(decoded) {
			targets = append(targets, value.Obj(raw))
		}
	}
	host, _, _ := strings.Cut(repo, "/")
	r := workflow.Runtime{Engine: &workflow.Engine{Config: config.Loader{Locations: loc}, Repository: repo, Upstream: *upstream}, API: github.CLI{Host: host, Directory: dir}, Locations: loc, Directory: dir, Repository: repo}
	report, err := r.RegistryReport(ctx, action, options, targets, history)
	if err != nil {
		return err
	}
	if *compact {
		report, err = ci.CompactFlakes(report, *offset, *limit)
		if err != nil {
			return err
		}
	}
	return emit(out, report)
}
