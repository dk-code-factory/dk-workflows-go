package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Only original user quotations can become historical instruction sources.
// Keep the cited public evidence, never a model's paraphrase or permissions.
func retainedDirections(direction string, old, current, report value.Map) []any {
	if direction == "" || value.Obj(old["assignment"])["body"] != direction || validateDecisionReport(report, old) != nil || len(value.List(report["open_questions"])) != 0 {
		return nil
	}
	var result []any
	for _, raw := range value.List(report["decisions"]) {
		var quotes, public []any
		usable := true
		for _, raw := range value.List(value.Obj(raw)["sources"]) {
			cite := value.Obj(raw)
			key := value.String(cite["source"])
			if key == "assignment" {
				quotes = append(quotes, cite["quote"])
				continue
			}
			if strings.HasPrefix(key, "retained:") || !value.Equal(old[key], current[key]) {
				usable = false
				break
			}
			public = append(public, cite)
		}
		if usable && len(public) > 0 {
			for _, q := range quotes {
				result = append(result, value.Map{"body": q, "public_sources": public})
			}
		}
	}
	return result
}

func (r *Runtime) priorDecisionSources(ctx context.Context, req Request, sources value.Map) error {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok || worker.Store == nil || worker.Store.Subject["pr"] != r.PR {
		return nil
	}
	store := worker.Store
	manifest, err := store.Read()
	if err != nil {
		return err
	}
	current, _, _ := strings.Cut(req.ID, "/")
	for key, raw := range value.Obj(manifest["entries"]) {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := value.Obj(raw)
		components := value.Obj(entry["components"])
		task := value.String(value.Obj(components["task"])["id"])
		run, _, _ := strings.Cut(task, "/")
		if run == current || !strings.HasSuffix(task, "/reconcile") || key != tasks.Key(store.Subject, task, semanticLeafSkill, nil) || entry["claim"] != nil || entry["invalidated"] != nil || entry["result"] == nil {
			continue
		}
		direction, err := plugin.DecisionInstruction(ctx, r.Locations, run, r.PR)
		if err != nil {
			return err
		}
		if direction == "" {
			continue
		}
		saved, err := store.Saved(entry)
		if err != nil {
			return err
		}
		if saved["status"] != "complete" {
			continue
		}
		saved, err = store.CompletedNativeReport(entry)
		if err != nil {
			return err
		}
		assignment, err := store.CapturedAssignment(tasks.Capture{Key: key, Components: components})
		if err != nil {
			return err
		}
		request := value.Obj(assignment["request"])
		discussion := value.Obj(value.Obj(request["inputs"])["discussion"])
		if request["id"] != task || request["role"] != "reviewer" || value.Obj(discussion["pull"])["URL"] != r.PR {
			continue
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil {
			return err
		}
		report, err := DecodeReport(string(original))
		if err != nil {
			return err
		}
		for _, field := range []string{"decisions", "open_questions", "complete", "findings"} {
			if !value.Equal(report[field], value.Obj(saved["normalized"])[field]) {
				return errors.New("prior decisions differ from original native report")
			}
		}
		for _, raw := range retainedDirections(direction, value.Obj(discussion["sources"]), sources, report) {
			item := value.Obj(raw)
			item["task"], item["fingerprint"] = task, saved["fingerprint"]
			sources["retained:"+value.MustDigest(item)] = item
		}
	}
	return nil
}
