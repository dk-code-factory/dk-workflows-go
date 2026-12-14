package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// partialAdmission observes a missing accepted envelope without manufacturing a
// replacement. Known scope can isolate other requests. A legacy empty control
// cannot distinguish failed preparation from a lost queued accepted envelope.
func (m *Manager) partialAdmission(ctx context.Context, id string) (row value.Map, scope *tasks.AdmissionScope, err error) {
	fail := func(cause error) (value.Map, *tasks.AdmissionScope, error) {
		return nil, nil, fmt.Errorf("workflow admission %s has missing/unroutable retained envelope; inspect control/workspace/native history: %w", id, cause)
	}
	if !runID.MatchString(id) {
		return fail(errors.New("invalid workflow id"))
	}
	control, err := tasks.OpenWorkflow(m.locations, id, "")
	if err != nil {
		return fail(err)
	}
	retained, err := control.ReadAdmission(ctx)
	if err != nil {
		return fail(err)
	}
	status := "envelope_missing"
	if raw, exists := retained["go_plugin_admission"]; exists {
		var s tasks.AdmissionScope
		if err = policies.Decode(raw, &s); err != nil {
			return fail(err)
		}
		if err = s.Validate(id, ""); err != nil {
			return fail(err)
		}
		scope = &s
	} else {
		root, pathErr := m.locations.Path("tasks")
		if pathErr != nil {
			return fail(pathErr)
		}
		workspaceRoot := filepath.Join(root, "managed-workspaces", id)
		if _, statErr := os.Stat(filepath.Join(workspaceRoot, "workspace.json")); statErr == nil {
			source, digest, readErr := gitstate.InspectWorkspaceAssignment(m.locations, id)
			if readErr != nil {
				return fail(readErr)
			}
			scope = &tasks.AdmissionScope{ID: id, Directory: source, InputDigest: digest}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return fail(statErr)
		} else {
			// These legacy shapes remain inspectable uncertainty. Empty task admission
			// does not establish whether workflow acceptance already occurred.
			pristine := retained["state"] == "queued" && retained["identity"] == nil && len(value.Obj(retained["tasks"])) == 0
			for key := range retained {
				if key != "schema" && key != "state" && key != "tasks" && key != "go_decision_policies" {
					pristine = false
				}
			}
			if retained["go_decision_policies"] != nil {
				if _, policyErr := policies.Load(retained); policyErr != nil {
					return fail(policyErr)
				}
			}
			if !pristine || !onlyAdmissionFiles(control.Root, map[string]bool{".lock": true, ".control.lock": true, "control.json": true}, false) || !onlyAdmissionFiles(workspaceRoot, map[string]bool{".lock": true}, true) {
				return fail(errors.New("legacy scope or prior effects cannot be established"))
			}
			status = "scope_unknown"
		}
	}
	state := "interrupted"
	ownerPath := filepath.Join(control.Root, ".lock")
	if _, statErr := os.Stat(ownerPath); statErr == nil {
		unlock, lockErr := storage.TryLockExisting(ownerPath)
		if lockErr == nil {
			defer unlock()
		} else if storage.LockHeld(lockErr) {
			state = "queued"
		} else {
			return fail(lockErr)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fail(statErr)
	}
	row = value.Map{"id": id, "skill": "", "directory": "", "pr": "", "state": state, "created": time.Time{}, "updated": time.Time{}, "admission_status": status, "resumable": false, "error": "accepted request envelope is unavailable; preserve and reconcile this admission ID before continuation"}
	if scope != nil {
		row["skill"], row["directory"], row["created"], row["updated"] = scope.Skill, scope.Directory, scope.Created, scope.Created
		row["admission_scope"] = value.Clone(scope)
	}
	return row, scope, nil
}
func onlyAdmissionFiles(directory string, allowed map[string]bool, missingOK bool) bool {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return missingOK
	}
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !allowed[entry.Name()] {
			return false
		}
	}
	return true
}
