package service

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Retained claims survive loss of the daemon. Only a task-specific recovery
// can replace one. A service restart supplies no such authority.
func activeAttempt(loc storage.Locations, repo, id string, in plugin.Input, linked string) error {
	subjects := []string{in.PR}
	if linked != "" && linked != in.PR {
		subjects = append(subjects, linked)
	}
	for _, pr := range subjects {
		store, err := tasks.NewImplementationStore(loc, repo, pr, in.Directory)
		if err != nil {
			return err
		}
		manifest, err := store.Read()
		if err != nil {
			return err
		}
		for _, raw := range value.Obj(manifest["entries"]) {
			entry := value.Obj(raw)
			completion := value.Obj(entry["go_completion"])
			if completion["outcome"] == "running" {
				for _, attempt := range value.List(entry["attempts"]) {
					if value.Obj(attempt)["id"] == completion["claim"] && value.Obj(attempt)["run"] == id {
						return errors.New("unresolved native completion")
					}
				}
			}
			if value.Obj(entry["claim"])["run"] == id {
				return errors.New("retained native attempt requires explicit reconciliation")
			}
		}
	}
	return nil
}

type obligation struct{ path, id, hash string }
type pending struct {
	failures   int
	journal    publication.Journal
	operations []obligation
}

func outstanding(loc storage.Locations, repo, id string, in plugin.Input, linked string) (pending, error) {
	j, err := publication.New(loc, in.Directory)
	if err != nil {
		return pending{}, err
	}
	p := pending{journal: j}
	seen := map[string]bool{}
	for _, target := range []string{repo, "initial:" + repo + ":" + id, in.PR, linked} {
		if target == "" {
			continue
		}
		ops, err := j.Operations(target)
		if err != nil {
			return pending{}, err
		}
		for _, op := range ops {
			key := value.String(op["operation_id"])
			if seen[key] {
				continue
			}
			seen[key] = true
			if op["status"] == "not_applied" && (target == "initial:"+repo+":"+id || value.Obj(value.Obj(op["request"])["approved"])["workflow"] == id) {
				p.failures++
			}
			if op["status"] == "pending" {
				p.operations = append(p.operations, obligation{value.String(op["operation"]), value.String(op["operation_id"]), value.String(op["request_hash"])})
			}
		}
	}
	return p, nil
}

// Controllers can still read the original operation and observe its effect.
// A disappeared journal or substituted request never proves reconciliation.
func (p pending) check(ctx context.Context) error {
	for _, item := range p.operations {
		if err := ctx.Err(); err != nil {
			return err
		}
		op, err := p.journal.Load(item.path)
		if err != nil || op["operation_id"] != item.id || op["request_hash"] != item.hash {
			return errors.New("prior publication identity unavailable or changed")
		}
		if op["status"] == "verified" || op["status"] == "not_applied" {
			continue
		}
		if op["status"] != "pending" || p.journal.Blocks(ctx, op, "resume") {
			return errors.New("prior publication requires reconciliation")
		}
	}
	return nil
}
