package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// setupPaths uses the same bounded logical/physical resolver as source capture,
// without reading file bytes or enlarging repository-tool permissions.
func setupPaths(ctx context.Context, directory string, paths *[]string) (*[]string, error) {
	if paths == nil {
		return nil, nil
	}
	selected, err := tasks.SelectSourcePaths(ctx, directory, *paths)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, path := range *paths {
		names[path] = true
	}
	for logical, physical := range selected.Routes {
		names[logical] = true
		names[value.String(physical)] = true
	}
	result := []string{}
	for path := range names {
		result = append(result, path)
	}
	sort.Strings(result)
	return &result, nil
}

func setupProjection(ctx context.Context, inventory config.SetupInventory, directory string, request Request, paths *[]string, delivery bool) (value.Map, error) {
	// Bindings and repository tools use task-directory coordinates. Resolve
	// aliases there before translating names into the discovery inventory's root.
	selected, err := setupPaths(ctx, directory, paths)
	if err != nil {
		return nil, err
	}
	if selected != nil && len(*selected) > 0 {
		root, err := filepath.Abs(directory)
		if err != nil {
			return nil, err
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return nil, err
		}
		for n, name := range *selected {
			rel, err := filepath.Rel(inventory.Directory, filepath.Join(root, filepath.FromSlash(name)))
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, errors.New("task source is outside setup inventory")
			}
			(*selected)[n] = filepath.ToSlash(rel)
		}
	}
	return inventory.GoverningForContext(ctx, request.Invocation.Skill, selected, delivery)
}

func (w *SDKWorker) setupContext(ctx context.Context, request Request, delivery bool) (value.Map, error) {
	if w.Directory == "" {
		return nil, nil
	}
	loader := w.Config
	// The public instruction-only SDK preparation shape historically permits a
	// zero loader. Resolve its normal read-only default; explicit locations/errors
	// are never replaced, and malformed private records still block consumption.
	if loader.Locations.Home == "" && loader.Locations.Env == nil {
		loader.Locations = storage.Default()
	}
	inspect := loader.InspectGoverningSetup
	directory := w.Directory
	if w.BoundedContext {
		inspect = loader.InspectSetupRequirements
		if w.prerequisiteDirectory != "" {
			directory = w.prerequisiteDirectory
		}
	}
	inventory, err := inspect(ctx, directory, w.Repository, w.Upstream, request.Validation)
	if err != nil {
		return nil, err
	}
	if w.BoundedContext {
		// Broker-only investigators consume prerequisite observations, never
		// checkout source selections resolved against their native scratch dir.
		skill := request.Invocation.Skill
		if skill == "" {
			skill = config.RepoDecisions
		}
		return inventory.GoverningForContext(ctx, skill, nil, delivery)
	}
	return setupProjection(ctx, inventory, w.Directory, request, sourcePaths(request), delivery)
}
