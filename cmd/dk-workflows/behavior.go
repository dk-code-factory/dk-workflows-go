package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func behaviorCommand(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	f := flag.NewFlagSet("config behavior-show", flag.ContinueOnError)
	f.SetOutput(log)
	skill := f.String("skill", "", "bundled skill")
	role := f.String("role", "default", "behavior role")
	list := f.Bool("roles", false, "list bundled roles")
	section := f.String("section", "", "default, effective or sources")
	local := f.String("behavior", "", "invocation-local behavior JSON file")
	options := f.String("options", "", "invocation-local options JSON file")
	dir := f.String("directory", ".", "checkout directory")
	repo := f.String("repository", "", "repository identity")
	upstream := f.String("upstream", "", "upstream repository")
	pr := f.String("pr", "", "PR URL")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *skill == "" || *role == "" {
		return errors.New("config behavior-show requires --skill and a nonempty role")
	}
	if *list {
		roles, err := config.Roles(*skill)
		if err != nil {
			return err
		}
		return emit(out, value.Map{"skill": config.CanonicalSkill(*skill), "roles": slices.Sorted(maps.Keys(roles))})
	}
	edits, err := read(*local)
	if err != nil {
		return err
	}
	opts, err := read(*options)
	if err != nil {
		return err
	}
	repository, parent, err := github.RepositoryContext(ctx, *dir, *repo, *pr, *upstream)
	if err != nil {
		return err
	}
	report, err := (config.Loader{Locations: loc}).InspectBehavior(*skill, *role, repository, parent, edits, opts, *section)
	if err != nil {
		return err
	}
	return emit(out, report)
}
