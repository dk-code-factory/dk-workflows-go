package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func approverHandoff(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	flags := flag.NewFlagSet("pr approver-handoff", flag.ContinueOnError)
	flags.SetOutput(log)
	pr := flags.String("pr", "", "canonical pull request URL")
	head := flags.String("head", "", "captured head SHA")
	upstream := flags.String("upstream", "", "upstream repository identity")
	options := flags.String("publisher-options", "", "local publisher options JSON file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *pr == "" || *head == "" {
		return errors.New("pr approver-handoff requires --pr and --head")
	}
	// No ambient checkout may contribute an unrelated upstream.
	if err := ctx.Err(); err != nil {
		return err
	}
	repo, err := github.PRRepository("", *pr)
	if err != nil {
		return err
	}
	local, err := read(*options)
	if err != nil {
		return err
	}
	r := workflow.Runtime{Engine: &workflow.Engine{Config: config.Loader{Locations: loc}, Repository: repo, Upstream: *upstream}, Repository: repo, PR: *pr}
	report, err := r.ApproverHandoff(*head, local)
	if err != nil {
		return err
	}
	return emit(out, report)
}
