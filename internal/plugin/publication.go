package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// RetainedPublicationAdmission reads the original standalone request. A child
// stage, a CLI payload or an edited task report cannot create this authority.
func RetainedPublicationAdmission(loc storage.Locations, id, directory string) (Input, error) {
	return RetainedPublicationAdmissionContext(context.Background(), loc, id, directory)
}

func RetainedPublicationAdmissionContext(ctx context.Context, loc storage.Locations, id, directory string) (Input, error) {
	control, err := tasks.OpenWorkflow(loc, id, directory)
	if err != nil {
		return Input{}, err
	}
	b, err := os.ReadFile(filepath.Join(control.Root, "run.json"))
	if err != nil {
		return Input{}, err
	}
	var r record
	if err = decodeRecord(b, &r); err != nil {
		return Input{}, err
	}
	if r.ID != id || r.State != "running" || r.Development != nil ||
		r.Input.Skill != "dk-workflows:dk-pr-publish" && r.Input.Skill != "dk-workflows:dk-pr-review-post" {
		return Input{}, errors.New("original standalone publication admission required")
	}
	if r.Input.ManagedWorkspace {
		workspace, err := gitstate.OpenWorkspace(loc, id, r.Input.Directory, value.MustDigest(r.Input))
		if err != nil {
			return Input{}, err
		}
		if err := workspace.VerifyCheckout(ctx, directory); err != nil {
			return Input{}, err
		}
	} else if r.Input.Directory != directory {
		return Input{}, errors.New("original standalone publication admission required")
	}
	return r.Input, nil
}
