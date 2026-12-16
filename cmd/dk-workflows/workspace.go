package main

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Validate ownership before resolving configuration. The accepted source keeps
// repository/upstream scope, while execution and capture use the owned checkout.
// RepositoryContext still resolves explicit overrides and PR contradictions.
func runWorkspace(ctx context.Context, loc storage.Locations, input value.Map, run, directory string, subjects ...string) (*gitstate.Workspace, string, error) {
	descriptor, exists := input["managed_workspace"]
	if !exists {
		return nil, directory, nil
	}
	binding := value.Obj(descriptor)
	id := value.String(input["id"])
	if input["retained_workflow"] != true || run != id || binding == nil {
		return nil, "", errors.New("managed workspace requires its retained request identity")
	}
	if len(subjects) == 2 && value.Obj(input["invocation"])["skill"] == config.DevelopSkill {
		original, err := plugin.RetainedDevelopment(loc, id)
		if err != nil {
			return nil, "", err
		}
		// Post-draft source intents remain in the real PR subject, while the
		// original admission still has no PR field. Recover those exact intents
		// before workspace admission, including after interrupted application.
		subjects = append([]string{}, subjects...)
		subjects[1] = original.LinkedPR
		if original.LinkedPR != "" {
			subjects[0] = original.LinkedRepository
		}
	}
	source := value.String(binding["source"])
	workspace, err := gitstate.OpenWorkspace(loc, id, source, value.String(binding["identity"]))
	if err != nil {
		return nil, "", err
	}
	info, err := workspace.Recover(ctx, len(subjects) == 2 && subjects[1] != "")
	if info.Directory != "" && len(subjects) == 2 {
		repository, _, resolveErr := github.RepositoryContext(ctx, source, subjects[0], subjects[1], "")
		if resolveErr != nil {
			return nil, "", errors.Join(err, resolveErr)
		}
		var store *tasks.Store
		if subjects[1] != "" {
			store, resolveErr = tasks.New(loc, repository, subjects[1], info.Directory)
		} else {
			store, resolveErr = tasks.NewImplementationStore(loc, repository, "", info.Directory)
		}
		if resolveErr != nil {
			return nil, "", errors.Join(err, resolveErr)
		}
		if reconcileErr := gitstate.ReconcileSourceEdits(ctx, store, workspace, info.Directory); reconcileErr != nil {
			return nil, "", errors.Join(err, reconcileErr)
		}
		info, err = workspace.Recover(ctx, len(subjects) == 2 && subjects[1] != "")
	}
	if err != nil {
		return nil, "", err
	}
	if info.Directory != directory {
		return nil, "", errors.New("runtime directory differs from owned workspace")
	}
	return workspace, source, nil
}
