package gitstate

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SourceEditLock shares the physical-root lock across subjects and processes
// using the same state root. It contains no task or workflow data.
func SourceEditLock(store *tasks.Store, directory string) (string, error) {
	identity, err := storage.DirectoryIdentity(directory)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(store.Root), "source-edit-locks", value.Hash([]byte(identity))+".lock"), nil
}

// ObserveSourceEdit is the read-only recovery primitive used before workspace
// admission, as well as immediately after application. Original intent and
// observations stay in the original task store; accepted effects never replay.
func ObserveSourceEdit(ctx context.Context, store *tasks.Store, workspace *Workspace, key, id string, intent value.Map) (value.Map, error) {
	directory := value.String(intent["directory"])
	if !value.Equal(intent["version"], 1) || directory == "" || value.Obj(intent["before"]) == nil || value.Obj(intent["after"]) == nil || value.Obj(intent["index"]) == nil {
		return nil, errors.New("damaged source effect plan")
	}
	tree, treeErr := tasks.SourceEffectTree(ctx, directory)
	snapshot, indexErr := InspectWorkspace(ctx, directory)
	entries := value.Map{}
	for path, file := range snapshot.Files {
		if len(file.Index) > 0 {
			entries[path] = file.Index
		}
	}
	index := value.Map{"head": snapshot.Head, "ref": snapshot.Ref, "staged": snapshot.Staged, "entries": entries}
	disposition := "uncertain"
	if treeErr == nil && indexErr == nil && value.Equal(index, intent["index"]) {
		if value.Equal(tree.Resources, intent["after"]) {
			disposition = "applied"
		} else if value.Equal(tree.Resources, intent["before"]) {
			disposition = "not-applied"
		}
	}
	var ownershipErr error
	if disposition == "applied" && workspace != nil {
		var before, after WorkspaceSnapshot
		b, err := json.Marshal(intent["workspace_before"])
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &before); err != nil {
			return nil, err
		}
		b, err = json.Marshal(intent["workspace_after"])
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &after); err != nil {
			return nil, err
		}
		paths := []string{}
		for _, raw := range value.List(value.Clone(intent["changes"])) {
			c := value.Obj(raw)
			paths = append(paths, value.String(c["path"]))
			if old := value.String(c["previous_path"]); old != "" {
				paths = append(paths, old)
			}
		}
		ownershipErr = workspace.AcceptOwned(ctx, before, after, paths)
		if ownershipErr != nil {
			disposition = "uncertain"
		}
	}
	observation := value.Map{"disposition": disposition, "tree": tree.Resources, "index": index}
	if err := errors.Join(treeErr, indexErr, ownershipErr); err != nil {
		observation["error"] = err.Error()
	}
	ref, err := store.ObserveSourceEdit(ctx, key, id, observation)
	receipt := value.Merge(observation, value.Map{"effect_id": id, "receipt": ref})
	if disposition == "uncertain" {
		err = errors.Join(err, errors.New("source effect is uncertain; read reconciliation required; files preserved"))
	}
	return receipt, errors.Join(err, treeErr, indexErr, ownershipErr)
}
func ReconcileSourceEdits(ctx context.Context, store *tasks.Store, workspace *Workspace, directory string) error {
	lock, err := SourceEditLock(store, directory)
	if err != nil {
		return err
	}
	unlock, err := storage.Lock(ctx, lock)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := store.SourceEdits("")
	if err != nil {
		return err
	}
	for _, row := range rows {
		obs := value.Obj(row["observation"])
		if obs["disposition"] == "applied" || obs["disposition"] == "not-applied" {
			continue
		}
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		// A subject store can also contain independent workspaces. Their original
		// ownership identity is never imported into this controller.
		if intent["directory"] != directory {
			continue
		}
		if _, err = ObserveSourceEdit(ctx, store, workspace, value.String(row["key"]), value.String(row["id"]), intent); err != nil {
			return err
		}
	}
	return nil
}
