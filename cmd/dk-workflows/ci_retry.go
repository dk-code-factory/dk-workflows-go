package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func retryCommand(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	if len(args) == 0 || args[0] != "inspect" && args[0] != "prepare" && args[0] != "publish" && args[0] != "reconcile" {
		return errors.New("ci retry requires inspect, prepare, publish or reconcile")
	}
	flags := flag.NewFlagSet("ci retry "+args[0], flag.ContinueOnError)
	flags.SetOutput(log)
	dispatch := args[0] == "publish" || args[0] == "reconcile"
	var operation string
	var authorize bool
	if dispatch {
		flags.StringVar(&operation, "operation", "", "prepared retry journal path")
	}
	if args[0] == "publish" {
		flags.BoolVar(&authorize, "authorize-retry", false, "authorize this single prepared retry")
	}
	var diagnosis, userRetry string
	var limit int
	if args[0] == "prepare" {
		flags.StringVar(&userRetry, "user-retry", "", "one explicit retry request JSON file")
		flags.StringVar(&diagnosis, "diagnosis", "", "native diagnosis JSON file")
		flags.IntVar(&limit, "automatic-limit", 3, "automatic retries per PR head (0..3)")
	}
	dir := flags.String("directory", ".", "checkout directory")
	repo := flags.String("repo", "", "repository for numeric PR")
	pr := flags.String("pr", "", "pull request URL or number")
	head := flags.String("head", "", "pinned full head SHA")
	input := flags.String("decision", "", "failing ci wait decision JSON file")
	upstream := flags.String("upstream", "", "inherited repository identity")
	behavior := flags.String("behavior", "", "invocation-local behavior JSON file")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *pr == "" || *head == "" || !dispatch && *input == "" {
		return errors.New("ci retry requires --pr, --head and --decision")
	}
	if dispatch && (operation == "" || *input != "" || *behavior != "" || args[0] == "publish" && !authorize) {
		return errors.New("use the original --operation and supply --authorize-retry only for publish")
	}
	decision, err := read(*input)
	if err != nil {
		return err
	}
	local, err := read(*behavior)
	if err != nil {
		return err
	}
	repository, url, parent, err := observationSubject(ctx, *dir, *repo, *pr, *upstream, os.Getenv("GH_REPO"), os.Getenv("GH_HOST"))
	if err != nil {
		return err
	}
	host, _, _ := strings.Cut(repository, "/")
	r := workflow.Runtime{Engine: &workflow.Engine{Config: config.Loader{Locations: loc}, Repository: repository, Upstream: parent}, API: github.CLI{Host: host, Directory: *dir}, Directory: *dir, Locations: loc, Repository: repository, PR: url}
	if dispatch {
		report, err := r.PublishRetry(ctx, *head, operation, args[0] == "reconcile")
		if err != nil {
			return err
		}
		return emit(out, report)
	}
	if args[0] == "prepare" {
		if diagnosis == "" {
			return errors.New("ci retry prepare requires --diagnosis")
		}
		assessment, err := read(diagnosis)
		if err != nil {
			return err
		}
		selection, err := read(userRetry)
		if err != nil {
			return err
		}
		if userRetry == "" {
			selection = nil
		}
		report, err := r.PrepareSelectedRetry(ctx, *head, decision, local, assessment, limit, selection)
		if err != nil {
			return err
		}
		return emit(out, report)
	}
	report, err := r.InspectRetry(ctx, *head, decision, local)
	if err != nil {
		return err
	}
	return emit(out, report)
}
