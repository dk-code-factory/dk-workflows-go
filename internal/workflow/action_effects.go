package workflow

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
)

func verifyPlannedSources(tree tasks.SelectedSources, changes []policies.Change, after bool) error {
	if changes == nil {
		return nil
	}
	for _, c := range changes {
		path, hash, mode := c.Path, c.Before, c.BeforeMode
		if c.Kind == "rename" {
			path = c.PreviousPath
			if !after {
				if _, exists := tree.Resources[c.Path]; exists {
					return errors.New("rename target contains existing foreign source")
				}
			}
		}
		if after {
			path, hash, mode = c.Path, c.After, c.AfterMode
		}
		raw, present := tree.Resources[path]
		entry := value.Obj(raw)
		if hash == "" {
			if present {
				return errors.New("planned absent source exists; needs-refresh")
			}
			continue
		}
		// projectInputTree records os.FileMode; only the permission/executable bits
		// belong to this regular-file effect contract.
		if !present || entry["kind"] != "file" || entry["sha256"] != hash || !value.Equal(entry["mode"], mode) {
			return errors.New("planned source bytes/mode changed; needs-refresh")
		}
		if after && c.Kind == "rename" {
			if _, exists := tree.Resources[c.PreviousPath]; exists {
				return errors.New("rename original remains; needs-reconciliation")
			}
		}
	}
	return nil
}
func verifySourceEffects(before, after tasks.SelectedSources, changes []policies.Change) error {
	if changes == nil {
		if !value.Equal(before, after) {
			return errors.New("unplanned source effect requires reconciliation")
		}
		return nil
	}
	expected := value.Merge(before.Resources, value.Map{})
	for _, c := range changes {
		if c.Kind == "rename" {
			delete(expected, c.PreviousPath)
		}
		if c.Kind == "delete" {
			delete(expected, c.Path)
		} else {
			expected[c.Path] = value.Map{"kind": "file", "sha256": c.After, "mode": c.AfterMode}
		}
	}
	if !value.Equal(expected, after.Resources) {
		return errors.New("source effect expanded or differs from exact plan; needs-reconciliation")
	}
	return verifyPlannedSources(after, changes, true)
}

// Source-only callbacks cannot claim a clean effect after index/history changes.
// Observe and preserve the actual post-state rather than attempting rollback.
func sourceIndexEvidence(ctx context.Context, directory string) (value.Map, error) {
	var err error
	directory, err = filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	for parent := directory; ; parent = filepath.Dir(parent) {
		if _, err := os.Lstat(filepath.Join(parent, ".git")); err == nil {
			observed, err := gitstate.InspectWorkspace(ctx, parent)
			if err != nil {
				return nil, err
			}
			entries := value.Map{}
			for path, file := range observed.Files {
				if len(file.Index) > 0 {
					entries[path] = file.Index
				}
			}
			return value.Map{"head": observed.Head, "ref": observed.Ref, "staged": observed.Staged, "entries": entries}, nil
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return value.Map{"kind": "no-git-index"}, nil
}
