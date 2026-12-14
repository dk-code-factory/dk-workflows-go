package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type validationEvidence struct {
	tasks.SelectedSources
	Foreign []goModuleResources
}

// Foreign compiler inputs are controller-private evidence. They never enlarge
// repository paths or read-tool capabilities supplied to a worker.
func validationSources(ctx context.Context, directory string, op ValidationOperation) (validationEvidence, error) {
	selected, err := tasks.CaptureSelectedSources(ctx, directory, op.Paths, nil)
	captured := validationEvidence{SelectedSources: selected}
	if err != nil {
		return captured, err
	}
	if op.goEvidence == nil {
		return captured, nil
	}
	for _, module := range op.goEvidence.Modules {
		fresh := module
		if module.MissingGoMod {
			if _, err := os.Lstat(filepath.Join(module.Directory, "go.mod")); !errors.Is(err, os.ErrNotExist) {
				return captured, errors.New("legacy extracted module declaration changed; needs-refresh")
			}
		}
		fresh.Files = map[string]string{}
		mod, err := regularGoInput(filepath.Dir(module.GoMod), filepath.Base(module.GoMod))
		if err != nil {
			return captured, err
		}
		fresh.GoModHash = value.Hash(mod)
		for path := range module.Files {
			if err := ctx.Err(); err != nil {
				return captured, err
			}
			root, name := module.Directory, path
			data, err := regularGoInput(root, name)
			if err != nil {
				return captured, err
			}
			fresh.Files[path] = value.Hash(data)
		}
		captured.Foreign = append(captured.Foreign, fresh)
	}
	return captured, nil
}
