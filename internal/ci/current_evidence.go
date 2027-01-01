package ci

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// TrackCheck confines private source capture to the current failed job.
// Supporting issues, historical attempts and follow-ups use the parent context.
func (r Registry) TrackCheck(ctx context.Context, head string, check value.Map) (context.Context, value.Map) {
	partial, _ := ctx.Value(diagnosticsKey{}).(value.Map)
	if partial == nil {
		return ctx, nil
	}
	item := value.Map{"link": check["link"], "check_name": check["name"], "check_workflow": check["workflow"]}
	evidence := value.Obj(partial["current"])
	if evidence == nil {
		evidence = value.Map{"repo": r.Repository, "head": head, "checks": []any{}}
		partial["current"] = evidence
		partial["registry"] = r
	}
	evidence["checks"] = append(value.List(evidence["checks"]), item)
	return github.WithAttemptSources(ctx, func(metadata value.Map, archive []byte) error {
		if metadata != nil {
			run := value.Obj(metadata["run"])
			item["run_id"], item["attempt"], item["workflow"] = run["id"], run["run_attempt"], run["path"]
			path, err := r.evidenceFile(metadata)
			if err != nil {
				return err
			}
			item["source_file"] = path
			return nil
		}
		path, err := r.evidencePath(value.Hash(archive) + ".zip")
		if err != nil {
			return err
		}
		if err := storage.Atomic(path, archive); err != nil {
			return err
		}
		item["archive_file"] = path
		return nil
	}), item
}

func retainChecks(partial value.Map, err error) error {
	reg, ok := partial["registry"].(Registry)
	if !ok || partial["evidence_file"] != nil {
		return nil
	}
	evidence := value.Obj(partial["current"])
	checks := value.List(evidence["checks"])
	if len(checks) == 0 {
		return nil
	}
	last := value.Obj(checks[len(checks)-1])
	if err != nil && last["steps"] == nil && last["error"] == nil && last["status"] != "completed" {
		last["error"] = err.Error()
	}
	path, writeErr := reg.evidenceFile(evidence)
	if writeErr == nil {
		partial["evidence_file"] = path
	}
	return writeErr
}

func (r Registry) evidencePath(file string) (string, error) {
	root := filepath.Join(filepath.Dir(r.Path), "flake-evidence")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("expected a private CI evidence directory")
	}
	return filepath.Join(root, file), nil
}
