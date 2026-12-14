package main

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Validate ownership before resolving configuration. The accepted source keeps
// repository/upstream scope, while execution and capture use the owned checkout.
// RepositoryContext still resolves explicit overrides and PR contradictions.
func runWorkspace(ctx context.Context, loc storage.Locations, input value.Map, run, directory string) (*gitstate.Workspace, string, error) {
	descriptor, exists := input["managed_workspace"]
	if !exists {
		return nil, directory, nil
	}
	binding := value.Obj(descriptor)
	id := value.String(input["id"])
	if input["retained_workflow"] != true || run != id || binding == nil {
		return nil, "", errors.New("managed workspace requires its retained request identity")
	}
	source := value.String(binding["source"])
	workspace, err := gitstate.OpenWorkspace(loc, id, source, value.String(binding["identity"]))
	if err != nil {
		return nil, "", err
	}
	info, err := workspace.Recover(ctx)
	if err != nil {
		return nil, "", err
	}
	if info.Directory != directory {
		return nil, "", errors.New("runtime directory differs from owned workspace")
	}
	return workspace, source, nil
}
