package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func observationSubject(ctx context.Context, dir, repo, pr, upstream, ghRepo, host string) (string, string, string, error) {
	numeric := pr != "" && strings.Trim(pr, "0123456789") == ""
	if numeric && repo == "" {
		repo = ghRepo
	}
	if strings.Count(repo, "/") == 1 {
		if host == "" {
			host = "github.com"
		}
		repo = host + "/" + repo
	}
	url := pr
	if numeric {
		url = ""
	}
	repository, parent, err := github.RepositoryContext(ctx, dir, repo, url, upstream)
	if err != nil {
		return "", "", "", err
	}
	if numeric {
		url = "https://" + strings.TrimPrefix(repository, "remote:") + "/pull/" + pr
	}
	subject, err := tasks.Identity(repository, url)
	if err != nil {
		return "", "", "", err
	}
	return value.String(subject["repository"]), value.String(subject["pr"]), parent, nil
}

func waitCommand(ctx context.Context, args []string, out, diagnostics io.Writer, loc storage.Locations) error {
	flags := flag.NewFlagSet("ci wait", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("directory", ".", "checkout directory")
	var repo string
	flags.StringVar(&repo, "repo", "", "owner/repository or host/owner/repository")
	flags.StringVar(&repo, "repository", "", "canonical repository")
	pr := flags.String("pr", "", "PR URL or number")
	head := flags.String("head", "", "full pinned commit SHA")
	upstream := flags.String("upstream", "", "inherited repository identity")
	options := flags.String("options", "", "invocation-local CI options JSON")
	noDiscovery := flags.Bool("no-discovery", false, "refresh linked issues without searching for new ones")
	flakeOptions := flags.String("flake-options", "", "invocation-local flake discovery options JSON file")
	rerun := flags.String("rerun-operation", "", "verified rerun operation file")
	retry := flags.Bool("retry-denied", false, "retry after repairing read access")
	fields := map[string]string{"timeout": "timeout_seconds", "interval": "poll_interval_seconds", "classification-timeout": "classification_timeout_seconds", "no-checks-grace": "no_checks_grace_seconds", "pending-extension": "pending_extension_seconds", "max-pending-extensions": "max_pending_extensions"}
	overrides := map[string]*int{}
	for name, key := range fields {
		overrides[name] = flags.Int(name, 0, key)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(out)
			flags.Usage()
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *head == "" || *pr == "" {
		return errors.New("ci wait requires --pr and --head")
	}
	settings, err := read(*options)
	if err != nil {
		return err
	}
	flags.Visit(func(f *flag.Flag) {
		if n := overrides[f.Name]; n != nil {
			settings[fields[f.Name]] = *n
		}
	})
	repository, url, parent, err := observationSubject(ctx, *dir, repo, *pr, *upstream, os.Getenv("GH_REPO"), os.Getenv("GH_HOST"))
	if err != nil {
		return err
	}
	host, _, _ := strings.Cut(repository, "/")
	r := workflow.Runtime{Engine: &workflow.Engine{Config: config.Loader{Locations: loc}, Repository: repository, Upstream: parent}, API: github.CLI{Host: host, Directory: *dir}, Directory: *dir, Locations: loc, Repository: repository, PR: url}
	progress := json.NewEncoder(diagnostics)
	flakes, err := read(*flakeOptions)
	if err != nil {
		return err
	}
	if *noDiscovery {
		ctx = ci.WithoutDiscovery(ctx)
	}
	report, err := r.WaitCIWithFlakes(ctx, *head, *rerun, settings, flakes, *retry, func(event value.Map) { _ = progress.Encode(event) })
	if err != nil {
		switch report["result"] {
		case "failure", "timeout", "no_checks", "head_changed":
		default:
			return err
		}
	}
	if writeErr := emit(out, report); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return &waitTerminalError{err}
	}
	return nil
}

// A terminal observation has already been emitted on stdout. Invalid input
// and failed reads have no decision, and use the helper error exit status.
type waitTerminalError struct{ error }

func (e *waitTerminalError) Unwrap() error { return e.error }

func isCIWait(args []string) bool {
	return len(args) >= 2 && args[0] == "ci" && args[1] == "wait"
}

func cliExitCode(args []string, err error) int {
	if err == nil {
		return 0
	}
	var terminal *waitTerminalError
	if isCIWait(args) && !errors.As(err, &terminal) {
		return 2
	}
	return 1
}
