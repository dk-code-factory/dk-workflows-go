package plugin

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

// RetainedPublicationAdmission reads the original standalone request. A child
// stage, a CLI payload or an edited task report cannot create this authority.
func RetainedPublicationAdmission(loc storage.Locations, id, directory string) (Input, error) {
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
	if r.ID != id || r.State != "running" || r.Input.Directory != directory || r.Development != nil ||
		r.Input.Skill != "dk-workflows:dk-pr-publish" && r.Input.Skill != "dk-workflows:dk-pr-review-post" {
		return Input{}, errors.New("original standalone publication admission required")
	}
	return r.Input, nil
}
