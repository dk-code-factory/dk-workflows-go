package workflow

import (
	"context"
	"sort"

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

func setupProjection(ctx context.Context, inventory config.SetupInventory, request Request, paths *[]string, delivery bool) (value.Map, error) {
	selected, err := setupPaths(ctx, inventory.Directory, paths)
	if err != nil {
		return nil, err
	}
	if delivery {
		return inventory.GoverningDeliveryFor(request.Invocation.Skill, selected)
	}
	return inventory.GoverningFor(request.Invocation.Skill, selected)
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
	if w.BoundedContext {
		inspect = loader.InspectSetupRequirements
	}
	inventory, err := inspect(ctx, w.Directory, w.Repository, w.Upstream, request.Validation)
	if err != nil {
		return nil, err
	}
	return setupProjection(ctx, inventory, request, sourcePaths(request), delivery)
}
