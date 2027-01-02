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
	return retainedPublisher(ctx, loc, id, directory, "publication")
}

// RetainedIncomingAdmission keeps the incoming workflow authority distinct
// from an explicit standalone publication request.
func RetainedIncomingAdmission(ctx context.Context, loc storage.Locations, id, directory string) (Input, error) {
	return retainedPublisher(ctx, loc, id, directory, "incoming")
}

func retainedPublisher(ctx context.Context, loc storage.Locations, id, directory string, mode string) (Input, error) {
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
	allowed := mode == "publication" && (r.Input.Skill == "dk-workflows:dk-pr-publish" || r.Input.Skill == "dk-workflows:dk-pr-review-post")
	if mode == "incoming" {
		allowed = (r.Input.Skill == "dk-workflows:dk-pr-review" || r.Input.Skill == "dk-workflows:dk-pr-iter") && r.Input.Inputs["analysis_only"] != true && r.Input.Inputs["publication"] == nil
	}
	if mode == "merge_after" {
		allowed = r.ServicePolicy == "" && r.MergeAfterDigest == value.MustDigest(r.Input) &&
			validateMergeAfter(r.Input) == nil && r.Input.Inputs["merge_after"] != nil
	}
	if r.ID != id || r.State != "running" || r.Development != nil || !allowed {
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

// RetainedMergeAdmission binds the user's combined instruction to the same
// running workflow, checkout and canonical PR across restarts.
func RetainedMergeAdmission(ctx context.Context, loc storage.Locations, id, directory string) (Input, error) {
	return retainedPublisher(ctx, loc, id, directory, "merge_after")
}

func validateMergeAfter(in Input) error {
	raw, ok := in.Inputs["merge_after"]
	if !ok {
		return nil
	}
	switch in.Skill {
	case "dk-workflows:dk-pr-iter", "dk-workflows:dk-pr-review", "dk-workflows:dk-pr-fix":
	default:
		return errors.New("merge_after requires a PR iteration, fix or review")
	}
	m := value.Obj(raw)
	if in.PR == "" || m["pr"] != in.PR || m["authorize_merge"] != true ||
		!value.Text(in.Request) || m["instruction"] != in.Request ||
		in.Inputs["analysis_only"] != nil && in.Inputs["analysis_only"] != false ||
		in.Inputs["publication"] != nil || in.Development != nil {
		return errors.New("merge_after requires separate explicit authorization, exact original instruction and one PR")
	}
	for key, v := range m {
		switch key {
		case "pr", "authorize_merge", "instruction":
		case "method":
			if v != "squash" && v != "merge" && v != "rebase" {
				return errors.New("unsupported merge_after method")
			}
		default:
			return errors.New("unsupported merge_after field")
		}
	}
	return nil
}
