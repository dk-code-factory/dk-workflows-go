package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func configHistoryCommand(ctx context.Context, action string, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	f.SetOutput(log)
	var filter config.RequestFilter
	var id, section string
	if action == "history" {
		f.StringVar(&filter.Repository, "repository", "", "repository filter")
		f.StringVar(&filter.Status, "status", "", "request status")
		f.StringVar(&filter.Domain, "domain", "", "operation domain")
		f.IntVar(&filter.Limit, "limit", 20, "maximum listed requests (1..100)")
	} else {
		f.StringVar(&id, "request-id", "", "retained configuration request")
		f.StringVar(&section, "section", "status", "status, ask, context, operations, assessment, decisions or progress")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || action != "history" && id == "" {
		return errors.New("request-show requires --request-id and history commands accept no positional arguments")
	}
	loader := config.Loader{Locations: loc}
	var report value.Map
	var err error
	if action == "history" {
		report, err = loader.RequestHistory(ctx, filter)
	} else {
		report, err = loader.RequestSection(ctx, id, section)
	}
	if err != nil {
		return err
	}
	return emit(out, report)
}
