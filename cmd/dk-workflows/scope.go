package main

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func scopeCommand(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("config scope", flag.ContinueOnError)
	f.SetOutput(log)
	dir := f.String("directory", ".", "checkout directory")
	repo := f.String("repository", "", "canonical repository")
	pr := f.String("pr", "", "canonical PR URL")
	parent := f.String("upstream", "", "explicit settings parent")
	scope := f.String("scope", "effective", "effective, repo or user")
	offline := f.Bool("offline", false, "use local Git metadata only")
	skill := f.String("skill", "", "inspect effective settings for a bundled skill")
	options := f.String("options", "", "invocation-local options JSON file")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *options != "" && *skill == "" || *skill != "" && *scope != "effective" {
		return errors.New("config scope accepts --options with --skill in effective scope only")
	}
	chain, err := github.ResolveSettingsChain(ctx, *dir, *repo, *pr, *parent, *offline)
	if err != nil {
		return err
	}
	keys, err := chain.Keys(*scope)
	if err != nil {
		return err
	}
	result := value.Map{"chain": chain, "keys": keys}
	if *skill != "" {
		local, err := read(*options)
		if err != nil {
			return err
		}
		settings, err := (config.Loader{Locations: loc}).Effective(*skill, chain.Repository, chain.Upstream, local)
		if err != nil {
			return err
		}
		result["configuration"] = settings
	}
	return emit(out, result)
}
