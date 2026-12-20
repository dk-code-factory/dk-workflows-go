//go:build dk_live_fixture

package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// HoldLiveDraftReceipt uses the existing fault seam only in the fixture binary.
// The real publisher must save an attributable draft result before the barrier.
func (r *Runtime) HoldLiveDraftReceipt(ctx context.Context, repository, id, base string, reached func(value.Map) error) {
	if r.developmentRepository() != repository || r.PR != "" {
		return
	}
	r.initialPublicationFault = func(phase string) error {
		if phase != "after-native-result" {
			return nil
		}
		journal, err := publication.New(r.Locations, r.Directory)
		if err != nil {
			return err
		}
		rows, err := journal.Operations(initialTarget(repository, id))
		if err != nil {
			return err
		}
		for _, row := range rows {
			request := value.Obj(row["request"])
			if request["kind"] != "initial-draft" || row["status"] != "pending" {
				continue
			}
			native, err := journal.Response(value.String(row["operation"]))
			if err != nil {
				return err
			}
			result, err := originalCreateResult(value.Map{"response": native})
			if err != nil {
				return err
			}
			number := value.Int(result["number"])
			pull := "https://" + repository + fmt.Sprintf("/pull/%d", number)
			branch := "dk-workflows/" + id
			head := value.Obj(result["head"])
			baseRef := value.Obj(result["base"])
			slug := strings.TrimPrefix(repository, "github.com/")
			if value.Obj(request["approved"])["request"] != id || number <= 0 || result["html_url"] != pull ||
				result["draft"] != true || head["ref"] != branch || baseRef["ref"] != base ||
				!strings.EqualFold(value.String(value.Obj(head["repo"])["full_name"]), slug) ||
				!strings.EqualFold(value.String(value.Obj(baseRef["repo"])["full_name"]), slug) {
				return errors.New("live draft fault requires the admitted fixture PR and durable native result")
			}
			if err = reached(value.Map{"workflow": id, "operation": row["operation_id"], "request_hash": row["request_hash"],
				"native_digest": value.MustDigest(native), "pr": pull, "head": head["sha"], "branch": branch, "base": base}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
}
