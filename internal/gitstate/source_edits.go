package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"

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

// SourceIndexEvidence retains the original root-relative index/history payload.
// Working bytes are observed separately by source-tree/workspace guards; avoid
// rescanning and hashing those bytes only to discard them from this evidence.
func SourceIndexEvidence(ctx context.Context, directory string) (value.Map, error) {
	if err := workspaceEnvironment(); err != nil {
		return nil, err
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	for parent := directory; ; parent = filepath.Dir(parent) {
		if _, err := os.Lstat(filepath.Join(parent, ".git")); err == nil {
			observe := func() (value.Map, error) {
				snapshot, err := inspectWorkspaceIndex(ctx, parent)
				if err != nil {
					return nil, err
				}
				entries := value.Map{}
				for path, file := range snapshot.Files {
					if len(file.Index) > 0 {
						entries[path] = file.Index
					}
				}
				return value.Map{"head": snapshot.Head, "ref": snapshot.Ref, "staged": snapshot.Staged, "entries": entries}, nil
			}
			a, err := observe()
			if err != nil {
				return nil, err
			}
			b, err := observe()
			if err != nil {
				return nil, err
			}
			if !value.Equal(a, b) {
				return nil, errors.New("source index/history changed during observation")
			}
			return b, nil
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return value.Map{"kind": "no-git-index"}, nil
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
	index, indexErr := SourceIndexEvidence(ctx, directory)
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
	rows, err := store.SourceEdits("")
	if err != nil {
		return err
	}
	endpoints := []string{}
	pending := map[string]bool{}
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		disposition := value.Obj(row["observation"])["disposition"]
		if intent["directory"] != directory || disposition == "applied" || disposition == "not-applied" {
			continue
		}
		pending[value.String(row["id"])] = true
		for _, raw := range value.List(intent["changes"]) {
			c := value.Obj(raw)
			endpoints = append(endpoints, value.String(c["path"]))
			if old := value.String(c["previous_path"]); old != "" {
				endpoints = append(endpoints, old)
			}
		}
	}
	unlock, err := LockSourceEdits(ctx, filepath.Dir(store.Root), directory, endpoints)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err = store.SourceEdits("")
	if err != nil {
		return err
	}
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		disposition := value.Obj(row["observation"])["disposition"]
		if intent["directory"] == directory && disposition != "applied" && disposition != "not-applied" && !pending[value.String(row["id"])] {
			return errors.New("source reconciliation changed during lock admission; read again")
		}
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

// VerifySourceEditContinuation proves cumulative source effects from an original
// task snapshot to the current workspace. Each step needs both an immutable
// applied task observation and its exact receipt in the workspace ownership
// chain. Neither observed dirt nor the cumulative Owned list supplies a step.
func VerifySourceEditContinuation(ctx context.Context, store *tasks.Store, workspace *Workspace, directory, activeKey string, anchor, tree, index value.Map) error {
	// Exact task-local proof retains existing non-workspace compatibility.
	if value.Equal(index, anchor["index"]) && value.Equal(tree, anchor["after"]) {
		return nil
	}
	if workspace == nil {
		return errors.New("cumulative source continuation needs workspace receipt proof")
	}
	rows, err := store.SourceEdits("")
	if err != nil {
		return err
	}
	steps := map[string][]value.Map{}
	anchorPresent, anchorKey := false, ""
	receiptKey := func(before, after, paths any) string { return value.MustDigest([]any{before, after, paths}) }
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		if intent["directory"] != directory {
			continue
		}
		disposition := value.Obj(row["observation"])["disposition"]
		if disposition == "not-applied" {
			continue
		}
		if disposition != "applied" {
			// The current operation checks authority again after retaining intent,
			// before changing any file. No sibling uncertainty is projected away.
			if row["key"] == activeKey && value.Equal(tree, intent["before"]) && value.Equal(index, intent["index"]) {
				continue
			}
			return errors.New("unresolved sibling source effect blocks continuation")
		}
		var before, after WorkspaceSnapshot
		if err = decodeSourceWorkspace(intent["workspace_before"], &before); err != nil {
			return err
		}
		if err = decodeSourceWorkspace(intent["workspace_after"], &after); err != nil {
			return err
		}
		paths := []string{}
		for _, raw := range value.List(intent["changes"]) {
			change := value.Obj(raw)
			paths = append(paths, value.String(change["path"]))
			if previous := value.String(change["previous_path"]); previous != "" {
				paths = append(paths, previous)
			}
		}
		sort.Strings(paths)
		if !value.Equal(paths, changedWorkspacePaths(before, after)) {
			return errors.New("source ownership receipt paths changed")
		}
		key := receiptKey(value.MustDigest(before), value.MustDigest(after), paths)
		steps[key] = append(steps[key], intent)
		if row["key"] == activeKey && value.Equal(intent, anchor) {
			anchorPresent, anchorKey = true, key
		}
	}
	if !anchorPresent {
		return errors.New("original source continuation receipt unavailable")
	}
	unlock, err := storage.Lock(ctx, filepath.Join(workspace.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	record, err := workspace.load()
	if err != nil {
		return err
	}
	if record.State != "ready" || record.Recreating || record.Directory != directory {
		return errors.New("source continuation workspace changed")
	}
	if err = workspace.verifyIdentity(ctx, record); err != nil {
		return err
	}
	current, err := inspectWorkspaceWithModes(ctx, directory, record.Expected)
	if err != nil {
		return err
	}
	if !value.Equal(current, record.Expected) {
		return errors.New("foreign workspace changes block source continuation")
	}
	entries := value.Map{}
	for path, file := range current.Files {
		if len(file.Index) > 0 {
			entries[path] = file.Index
		}
	}
	if !value.Equal(index, value.Map{"head": current.Head, "ref": current.Ref, "staged": current.Staged, "entries": entries}) {
		return errors.New("source continuation index proof changed")
	}
	receipts := []value.Map{}
	anchorOwned := false
	for id := record.Receipt; id != ""; {
		receipt, err := workspace.readEvidence("receipts", id)
		if err != nil {
			return err
		}
		receipts = append(receipts, receipt)
		anchorOwned = anchorOwned || receiptKey(receipt["before"], receipt["after"], receipt["paths"]) == anchorKey
		id = value.String(receipt["previous"])
	}
	if !anchorOwned {
		return errors.New("original task effect lacks workspace ownership receipt")
	}
	var target WorkspaceSnapshot
	if err = decodeSourceWorkspace(anchor["workspace_after"], &target); err != nil {
		return err
	}
	targetHash, currentHash := value.MustDigest(target), value.MustDigest(current)
	observed := tree
	workingIndex := index
	for _, receipt := range receipts {
		if currentHash == targetHash && value.Equal(observed, anchor["after"]) {
			break
		}
		if receipt["after"] != currentHash {
			return errors.New("source continuation receipt chain changed")
		}
		if value.Text(receipt["commit_preparation"]) {
			workingIndex, err = workspace.rewindSourceCommit(ctx, receipt, workingIndex)
			if err != nil {
				return err
			}
			currentHash = value.String(receipt["before"])
			continue
		}
		var selected value.Map
		for _, intent := range steps[receiptKey(receipt["before"], receipt["after"], receipt["paths"])] {
			if value.Equal(observed, intent["after"]) && value.Equal(workingIndex, intent["index"]) {
				if selected != nil && !value.Equal(selected["before"], intent["before"]) {
					return errors.New("ambiguous cumulative source receipt")
				}
				selected = intent
			}
		}
		if selected == nil {
			return errors.New("workspace effect lacks applied source continuation proof")
		}
		observed = value.Obj(selected["before"])
		currentHash = value.String(receipt["before"])
	}
	if currentHash != targetHash || !value.Equal(observed, anchor["after"]) || !value.Equal(workingIndex, anchor["index"]) {
		return errors.New("source continuation does not reach original task output")
	}
	fresh, err := tasks.SourceEffectTree(ctx, directory)
	if err != nil || !value.Equal(fresh.Resources, tree) {
		return errors.Join(err, errors.New("source changed during cumulative ownership proof"))
	}
	return nil
}

func decodeSourceWorkspace(raw any, snapshot *WorkspaceSnapshot) error {
	if err := decodeSourceJSON(raw, snapshot); err != nil {
		return err
	}
	if snapshot.Files == nil || snapshot.Staged == nil || snapshot.Head == "" || snapshot.Ref == "" {
		return errors.New("missing source workspace snapshot")
	}
	return nil
}
func decodeSourceJSON(raw any, target any) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}
