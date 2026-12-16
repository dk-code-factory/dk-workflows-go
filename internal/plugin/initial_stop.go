package plugin

import (
	"context"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// InitialPublicationStop retains a terminal lifecycle observation in the existing
// workflow control. Reopening/recreation cannot revive this original authority.
func InitialPublicationStop(ctx context.Context, control *tasks.Workflow, id string, publication *InitialPublication, cause error) error {
	if control == nil || publication == nil {
		return cause
	}
	var lifecycle *github.LifecycleError
	code := ""
	if errors.As(cause, &lifecycle) {
		code = lifecycle.Code
	}
	if code != "pr_closed" && code != "pr_merged" && code != "branch_deleted" {
		return cause
	}
	record := value.Map{"version": 1, "request": id, "publication": value.MustDigest(publication), "code": code}
	err := control.PolicyControl(context.WithoutCancel(ctx), func(m value.Map) error {
		if old, present := m["go_initial_publication_stop"]; present {
			if !value.Equal(old, record) {
				return errors.New("original initial publication stop remains binding")
			}
			return nil
		}
		m["go_initial_publication_stop"] = record
		return nil
	})
	return errors.Join(cause, err)
}
func CheckInitialPublicationStop(ctx context.Context, control *tasks.Workflow, id string, publication *InitialPublication) error {
	if control == nil || publication == nil {
		return errors.New("initial publication control/authority unavailable")
	}
	return control.InspectPolicies(ctx, func(m value.Map) error {
		raw, present := m["go_initial_publication_stop"]
		if !present {
			return nil
		}
		old := value.Obj(raw)
		if len(old) != 4 || !value.Equal(old["version"], 1) || old["request"] != id || old["publication"] != value.MustDigest(publication) || (old["code"] != "pr_closed" && old["code"] != "pr_merged" && old["code"] != "branch_deleted") {
			return errors.New("initial publication stop proof damaged or newer")
		}
		return fmt.Errorf("%s: original initial publication stopped; replacement/reopening needs a new authorized action", old["code"])
	})
}
