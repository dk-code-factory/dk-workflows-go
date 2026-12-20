//go:build dk_live_fixture

package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// UseLiveRestrictedClaudeReport selects SDK structured output for one
// admitted standalone fixture assignment. Ordinary leaf setup and Go report
// validation still govern the assignment.
func (r *Runtime) UseLiveRestrictedClaudeReport(worker *SDKWorker, id string) error {
	if r.PR != "" || r.Workspace != nil || r.Engine == nil || r.Engine.BeforeLeaf == nil || r.Engine.Worker != worker {
		return errors.New("structured fixture report requires the bound standalone validation worker")
	}
	before := r.Engine.BeforeLeaf
	r.Engine.BeforeLeaf = func(ctx context.Context, request Request) (Request, error) {
		prepared, err := before(ctx, request)
		if err != nil || request.ID != id {
			return prepared, err
		}
		provider, model := worker.selection(prepared)
		if prepared.ID != id || prepared.Role != "validation-controller" || prepared.Invocation.Role != prepared.Role ||
			prepared.Invocation.Skill != "" || provider != agents.Claude || model != worker.Model || r.Engine.Lifecycle != nil {
			return prepared, errors.New("standalone validation fixture assignment changed before structured report preparation")
		}
		prepared.nativeOutputSchema = liveRestrictedReportSchema()
		return prepared, nil
	}
	return nil
}

func liveRestrictedReportSchema() value.Map {
	text := value.Map{"type": "string"}
	texts := value.Map{"type": "array", "items": text}
	check := value.Map{"type": "object", "additionalProperties": false, "required": []string{"id", "status"}, "properties": value.Map{
		"id": text, "status": text, "evidence": texts, "reason": text,
	}}
	return value.Map{"type": "object", "additionalProperties": false, "required": []string{"complete", "summary", "findings", "evidence", "checklist"}, "properties": value.Map{
		"complete": value.Map{"type": "boolean"}, "summary": text, "findings": texts, "evidence": texts,
		"checklist": value.Map{"type": "array", "items": check},
	}}
}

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
