package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type implementationSession struct {
	mu         sync.Mutex
	store      *tasks.Store
	capture    tasks.Capture
	claim      string
	baseline   value.Map
	workspace  *gitstate.Workspace
	authority  func(context.Context, policies.Action) error
	reconcile  func(context.Context) error
	ownedReads map[string]bool
	// fault is fixture-only interruption injection at the real effect boundaries.
	fault func(string) error
}
type fileEffect struct {
	Kind         string `json:"kind"`
	Path         string `json:"path"`
	PreviousPath string `json:"previous_path,omitempty"`
	Expected     string `json:"expected_sha256"`
	ExpectedMode uint32 `json:"expected_mode"`
	Content      string `json:"content,omitempty"`
	Mode         uint32 `json:"mode"`
}

func implementationTool(directory string, request Request) agents.Tool {
	return agents.Tool{Name: "apply_file_effect", Description: "Apply one exact owned source effect (add, modify, delete, rename or mode) with durable intent and observed receipt. Supply expected SHA-256 and permission mode; creation requires empty SHA and zero expected mode.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"add", "modify", "delete", "rename", "mode"}}, "path": map[string]any{"type": "string"}, "previous_path": map[string]any{"type": "string"}, "expected_sha256": map[string]any{"type": "string"}, "expected_mode": map[string]any{"type": "integer"}, "content": map[string]any{"type": "string", "maxLength": 8388608}, "mode": map[string]any{"type": "integer"}}, "required": []string{"kind", "path", "expected_sha256", "expected_mode", "mode"}, "additionalProperties": false}, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
		var effect fileEffect
		decoder := json.NewDecoder(strings.NewReader(string(b)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&effect); err != nil {
			return nil, err
		}
		return applyImplementationEffect(ctx, directory, request, effect)
	}}
}
func editChanges(effect fileEffect) ([]policies.Change, error) {
	if len(effect.Content) > 8<<20 || effect.Mode > 0777 || effect.ExpectedMode > 0777 {
		return nil, errors.New("source content or mode outside effect bound")
	}
	c := policies.Change{Path: effect.Path, PreviousPath: effect.PreviousPath, Kind: effect.Kind, Before: effect.Expected, BeforeMode: effect.ExpectedMode, AfterMode: effect.Mode}
	switch effect.Kind {
	case "add", "modify":
		c.After = value.Hash([]byte(effect.Content))
	case "delete":
		if effect.Content != "" || effect.Mode != 0 {
			return nil, errors.New("delete has no resulting content or mode")
		}
	case "rename", "mode":
		if effect.Content != "" {
			return nil, errors.New("rename/mode must preserve source bytes")
		}
		c.After = effect.Expected
	default:
		return nil, errors.New("unsupported source effect")
	}
	if effect.Kind != "rename" && effect.PreviousPath != "" {
		return nil, errors.New("only rename has an original endpoint")
	}
	if (c.Kind == "modify" || c.Kind == "mode") && c.Before == c.After && c.BeforeMode == c.AfterMode {
		return nil, errors.New("source effect is an empty plan")
	}
	changes := []policies.Change{c}
	return changes, (policies.Action{Boundary: "apply", Changes: changes, Evidence: value.MustDigest(effect)}).Validate()
}
func expectedSourceTree(before value.Map, changes []policies.Change) value.Map {
	after := value.Clone(before).(value.Map)
	for _, c := range changes {
		if c.Kind == "rename" {
			delete(after, c.PreviousPath)
		}
	}
	for _, c := range changes {
		if c.Kind == "delete" {
			delete(after, c.Path)
			continue
		}
		after[c.Path] = value.Map{"kind": "file", "sha256": c.After, "mode": c.AfterMode}
		for parent := filepath.ToSlash(filepath.Dir(c.Path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
			if _, exists := before[parent]; exists {
				break
			}
			after[parent] = value.Map{"kind": "directory", "mode": uint32(0755)}
		}
	}
	return after
}

func expectedWorkspace(before gitstate.WorkspaceSnapshot, changes []policies.Change) gitstate.WorkspaceSnapshot {
	raw := value.Clone(before)
	b, _ := json.Marshal(raw)
	var after gitstate.WorkspaceSnapshot
	_ = json.Unmarshal(b, &after)
	for _, c := range changes {
		if c.Kind == "rename" {
			source := after.Files[c.PreviousPath]
			source.Kind = "missing"
			source.Hash = ""
			source.Executable = false
			source.Mode = nil
			if len(source.Index) == 0 {
				delete(after.Files, c.PreviousPath)
			} else {
				after.Files[c.PreviousPath] = source
			}
		}
		target := after.Files[c.Path]
		if c.Kind == "delete" {
			target.Kind = "missing"
			target.Hash = ""
			target.Executable = false
			target.Mode = nil
			if len(target.Index) == 0 {
				delete(after.Files, c.Path)
				continue
			}
		} else {
			target.Kind = "file"
			target.Hash = c.After
			target.Executable = c.AfterMode&0100 != 0
			mode := c.AfterMode
			target.Mode = &mode
		}
		after.Files[c.Path] = target
	}
	return after
}

type sourceEffectLockedKey struct{}

func applyImplementationEffect(ctx context.Context, directory string, request Request, effect fileEffect) (any, error) {
	result, err := applyLockedImplementationEffect(ctx, directory, request, effect)
	var movement *integrationMovementError
	if !errors.As(err, &movement) || !integrationMovementOnly(err) || request.implementation == nil || request.implementation.reconcile == nil {
		return result, err
	}
	if result != nil && value.Obj(result)["disposition"] != "applied" && value.Obj(result)["disposition"] != "not-applied" {
		return result, err
	}
	// The locked operation has returned and released both task and physical
	// locks. Reconcile once under the same authority; never resend an accepted or
	// uncertain file effect, nor repeat the original native assignment.
	if e := request.implementation.reconcile(ctx); e != nil {
		return result, errors.Join(err, e)
	}
	if value.Obj(result)["disposition"] == "applied" {
		return result, nil
	}
	if result != nil && value.Obj(result)["disposition"] != "not-applied" {
		return result, err
	}
	return applyLockedImplementationEffect(ctx, directory, request, effect)
}
func integrationMovementOnly(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(*integrationMovementError); ok {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !integrationMovementOnly(child) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return integrationMovementOnly(wrapped.Unwrap())
	}
	return false
}
func applyLockedImplementationEffect(ctx context.Context, directory string, request Request, effect fileEffect) (any, error) {
	s := request.implementation
	if s == nil || request.Role != "implementation" {
		return nil, errors.New("managed source edits require the active implementation task capability")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changes, err := editChanges(effect)
	if err != nil {
		return nil, err
	}
	// Resolve endpoints before lock admission, then verify those routes again
	// under the complete lock set before comparing source bytes.
	scope := request
	scope.sourceFiles = nil
	planned, err := resolveDeclaredEffects(ctx, directory, scope, changes)
	if err != nil {
		return nil, err
	}
	endpoints := []string{}
	for _, change := range append(append([]policies.Change{}, changes...), planned.Physical...) {
		endpoints = append(endpoints, change.Path)
		if change.PreviousPath != "" {
			endpoints = append(endpoints, change.PreviousPath)
		}
	}
	if request.prosePatch != nil {
		if err := checkProseEffect(ctx, directory, request, effect, endpoints); err != nil {
			return nil, err
		}
	}
	unlock, err := gitstate.LockSourceEdits(ctx, filepath.Dir(s.store.Root), directory, endpoints)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ctx = context.WithValue(ctx, sourceEffectLockedKey{}, true)
	if s.workspace != nil {
		if err = s.workspace.CheckSourceOwnership(ctx, endpoints); err != nil {
			return nil, err
		}
	}

	// The immutable source selection controls expansion. Read tools retain their
	// captured file allowlist; only this controller may create newly selected paths.
	resolved, err := resolveDeclaredEffects(ctx, directory, scope, changes)
	if err != nil {
		return nil, err
	}
	if !value.Equal(resolved, planned) {
		return nil, errors.New("source routes changed during parent lock admission")
	}
	before, err := sourceEffectTree(ctx, directory)
	if err != nil {
		return nil, err
	}
	index, err := sourceIndexEvidence(ctx, directory)
	if err != nil {
		return nil, err
	}
	if !value.Equal(before.Resources, s.baseline["tree"]) || !value.Equal(index, s.baseline["index"]) {
		if err = advanceImplementationIntegration(ctx, directory, request, before.Resources, index); err != nil {
			anchor := value.Obj(s.baseline["projection_anchor"])
			if anchor == nil {
				return nil, errors.Join(errors.New("source or index changed outside accepted effects; reconcile foreign work"), err)
			}
			integrated, err := verifyImplementationContinuation(ctx, s.store, s.workspace, directory, s.capture.Key, request, anchor, before.Resources, index)
			if err != nil {
				return nil, err
			}
			if err = verifyImplementationSourceScope(request, anchor, before.Resources, resolved.Routes); err != nil {
				return nil, err
			}
			// A failed precondition or authority check can abort this edit
			// before it writes a receipt. A retry must start from the complete
			// verified generation, including accepted sibling effects.
			if s.workspace != nil {
				snapshot, err := s.workspace.Snapshot(ctx)
				if err != nil {
					return nil, err
				}
				s.baseline["workspace"] = snapshot
			}
			if integrated {
				delete(s.baseline, "projection_anchor")
			}
			s.baseline["tree"] = before.Resources
			s.baseline["index"] = index
		}
	}
	if err = verifyPlannedSources(before, resolved.Physical, false); err != nil {
		return nil, err
	}
	after := expectedSourceTree(before.Resources, resolved.Physical)
	action := policies.Action{Boundary: "apply", Changes: resolved.Gated, Evidence: value.MustDigest(value.Map{"routes": resolved.Routes, "before": before.Resources, "index": index})}
	if err = checkDecisionAction(ctx, request, nil, action); err != nil {
		return nil, err
	}
	if err = checkActionAuthorities(ctx, request, action); err != nil {
		return nil, err
	}
	if s.fault != nil {
		if err = s.fault("before-authority"); err != nil {
			return nil, err
		}
	}
	if s.authority != nil {
		if err = s.authority(ctx, action); err != nil {
			return nil, err
		}
	}
	var workspaceBefore, workspaceAfter any
	if s.workspace != nil {
		snapshot, e := s.workspace.Snapshot(ctx)
		if e != nil {
			return nil, e
		}
		workspaceBefore = snapshot
		workspaceAfter = expectedWorkspace(snapshot, resolved.Physical)
	}
	intent := value.Map{"version": 1, "directory": directory, "action": action, "routes": resolved.Routes, "changes": resolved.Physical, "before": before.Resources, "after": after, "index": index, "original_resources": s.baseline["original_resources"], "original_routes": s.baseline["original_routes"], "workspace_before": workspaceBefore, "workspace_after": workspaceAfter}
	if original := value.Obj(s.baseline["original_decision_context"]); original != nil {
		intent["original_decision_context"] = original
	}
	if s.fault != nil {
		if err = s.fault("before-intent"); err != nil {
			return nil, err
		}
	}
	id, err := s.store.BeginSourceEdit(ctx, s.capture, s.claim, intent)
	if err != nil {
		return nil, err
	}
	if s.fault != nil {
		if err = s.fault("after-intent"); err != nil {
			return nil, err
		}
	}
	// Observe again under the cooperative lock immediately before the affected
	// filesystem operations. Arbitrary external writers remain a finite-read race.
	now, readErr := sourceEffectTree(ctx, directory)
	routes, routeErr := resolveDeclaredEffects(ctx, directory, scope, changes)
	indexNow, indexErr := sourceIndexEvidence(ctx, directory)
	if readErr != nil || routeErr != nil || indexErr != nil || !value.Equal(now.Resources, before.Resources) || !value.Equal(routes, resolved) || !value.Equal(indexNow, index) {
		err = errors.Join(readErr, routeErr, indexErr, errors.New("source plan changed after durable intent"))
	} else if err = checkDecisionAction(ctx, request, nil, action); err == nil {
		if err = checkActionAuthorities(ctx, request, action); err == nil {
			err = ctx.Err()
		}
		if err == nil && s.authority != nil {
			err = s.authority(ctx, action)
		}
		if err == nil {
			err = performSourceEffect(directory, effect, resolved.Physical[0], s.fault)
		}
	}
	if s.fault != nil {
		if faultErr := s.fault("after-application"); faultErr != nil {
			return nil, errors.Join(err, faultErr)
		}
	}
	observeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer cancel()
	receipt, observeErr := observeImplementationEffect(observeCtx, s.store, s.workspace, s.capture.Key, id, intent)
	if value.Obj(receipt)["disposition"] == "applied" {
		s.baseline["tree"] = after
		// Match BeginSourceEdit's durable JSON normalization, including typed
		// action/workspace snapshots; the original persisted intent stays intact.
		if workspaceAfter != nil {
			s.baseline["workspace"] = workspaceAfter
		}
		s.baseline["projection_anchor"] = value.Clone(intent)
		if s.ownedReads == nil {
			s.ownedReads = map[string]bool{}
		}
		s.ownedReads[effect.Path] = true
		for _, c := range resolved.Physical {
			s.ownedReads[c.Path] = true
			if c.PreviousPath != "" {
				s.ownedReads[c.PreviousPath] = true
			}
		}
		// The applied observation survives cancellation. Live PR authority is
		// a separate check with its own deadline and the working context's cancellation.
		authorityCtx := observeCtx
		livePR := value.Text(s.store.Subject["pr"])
		if livePR {
			cancel()
			var cancelAuthority context.CancelFunc
			authorityCtx, cancelAuthority = context.WithTimeout(ctx, livePRFreshnessTimeout)
			defer cancelAuthority()
		}
		observeErr = errors.Join(observeErr, checkActionAuthorities(authorityCtx, request, action))
		if s.authority != nil {
			observeErr = errors.Join(observeErr, s.authority(authorityCtx, action))
		}
		if livePR {
			observeErr = errors.Join(observeErr, authorityCtx.Err())
		}
	}
	if s.fault != nil {
		if faultErr := s.fault("after-receipt"); faultErr != nil {
			return compactSourceReceipt(receipt, intent), errors.Join(err, observeErr, faultErr)
		}
	}
	return compactSourceReceipt(receipt, intent), errors.Join(err, observeErr)
}

// createSourceParents makes the exact parents covered by the retained intent.
// Existing directories reported by Mkdir are left unchanged. Descriptor/inode
// comparisons reject replacements detectable between observations, but Mkdir
// supplies no descriptor: a replacement before the first Lstat may be chmodded.
// A successful descriptor path establishes the intended 0755 mode.
func createSourceParents(root, parent string, fault func(string) error) error {
	rel, err := filepath.Rel(root, parent)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("source parent escapes checkout")
	}
	current := root
	if rel == "." {
		return nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		err := os.Mkdir(current, 0755)
		if errors.Is(err, os.ErrExist) {
			info, e := os.Lstat(current)
			if e != nil {
				return e
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("source parent changed type")
			}
			continue
		}
		if err != nil {
			return err
		}
		created, err := os.Lstat(current)
		if err != nil {
			return err
		}
		f, err := os.Open(current)
		if err != nil {
			return err
		}
		opened, statErr := f.Stat()
		if statErr != nil || !opened.IsDir() || !os.SameFile(created, opened) {
			f.Close()
			return errors.New("new source parent was replaced")
		}
		if fault != nil {
			if err = fault("after-parent-opened"); err != nil {
				f.Close()
				return err
			}
		}
		err = f.Chmod(0755)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
		observed, err := os.Lstat(current)
		if err != nil || !os.SameFile(created, observed) {
			return errors.New("new source parent changed during creation")
		}
	}
	return nil
}

func performSourceEffect(directory string, effect fileEffect, c policies.Change, fault func(string) error) error {
	target := filepath.Join(directory, filepath.FromSlash(c.Path))
	source := target
	if c.Kind == "rename" {
		source = filepath.Join(directory, filepath.FromSlash(c.PreviousPath))
	}
	switch c.Kind {
	case "delete":
		return os.Remove(source)
	case "mode":
		data, _, err := storage.ReadRegular(source, 8<<20)
		if err != nil {
			return err
		}
		return replaceSourceBytes(target, data, c)
	case "rename":
		if err := createSourceParents(directory, filepath.Dir(target), fault); err != nil {
			return err
		}
		data, mode, err := storage.ReadRegular(source, 8<<20)
		if err != nil {
			return err
		}
		if value.Hash(data) != c.Before || uint32(mode) != c.BeforeMode {
			return errors.New("rename source changed before application")
		}
		temp, err := os.CreateTemp(filepath.Dir(target), ".workflow-edit-")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		if err = temp.Chmod(os.FileMode(c.AfterMode)); err == nil {
			_, err = temp.Write(data)
		}
		if err == nil {
			err = temp.Sync()
		}
		closeErr := temp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err = os.Link(temp.Name(), target); err != nil {
			return err
		}
		// Remove the preparation entry before post-state observation/interruption.
		if err = os.Remove(temp.Name()); err != nil {
			return err
		}
		if fault != nil {
			if err = fault("during-rename"); err != nil {
				return err
			}
		}
		data, mode, err = storage.ReadRegular(source, 8<<20)
		if err != nil {
			return err
		}
		if value.Hash(data) != c.Before || uint32(mode) != c.BeforeMode {
			return errors.New("rename source changed; both endpoints preserved")
		}
		return os.Remove(source)
	case "add", "modify":
		if err := createSourceParents(directory, filepath.Dir(target), fault); err != nil {
			return err
		}
		if fault != nil {
			if err := fault("after-parents"); err != nil {
				return err
			}
		}
		temp, err := os.CreateTemp(filepath.Dir(target), ".workflow-edit-")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		if err = temp.Chmod(os.FileMode(c.AfterMode)); err == nil {
			_, err = temp.WriteString(effect.Content)
		}
		if err == nil {
			err = temp.Sync()
		}
		closeErr := temp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		// Recompare the exact endpoint after preparing replacement bytes.
		if c.Kind == "add" {
			return os.Link(temp.Name(), target)
		}
		b, mode, err := storage.ReadRegular(target, 8<<20)
		if err != nil {
			return err
		}
		if value.Hash(b) != c.Before || uint32(mode) != c.BeforeMode {
			return errors.New("source changed while preparing replacement")
		}
		return os.Rename(temp.Name(), target)
	}
	return errors.New("unknown source effect")
}
func observeImplementationEffect(ctx context.Context, store *tasks.Store, workspace *gitstate.Workspace, key, id string, intent value.Map) (value.Map, error) {
	return gitstate.ObserveSourceEdit(ctx, store, workspace, key, id, intent)
}

// ReconcileImplementationEffects never executes filesystem mutations or native work.
func (r *Runtime) ReconcileImplementationEffects(ctx context.Context) error {
	if r.Effects == nil {
		return nil
	}
	return gitstate.ReconcileSourceEdits(ctx, r.Effects, r.Workspace, r.Directory)
}
func (d LeafDefinition) projectImplementationSources(ctx context.Context, request Request, resources, routes value.Map) (value.Map, value.Map, value.Map, error) {
	tree, err := sourceEffectTree(ctx, d.Directory)
	if err != nil {
		return nil, nil, nil, err
	}
	index, err := sourceIndexEvidence(ctx, d.Directory)
	if err != nil {
		return nil, nil, nil, err
	}
	for logical, raw := range resources {
		resource := value.Obj(raw)
		if resource["kind"] != "file" {
			continue
		}
		physical := value.String(routes[logical])
		if physical == "" {
			physical = logical
		}
		if observed := value.Obj(tree.Resources[physical]); observed["kind"] == "file" {
			resource["mode"] = observed["mode"]
		}
	}
	baseline := value.Map{"tree": tree.Resources, "index": index, "original_resources": resources, "original_routes": routes}
	if request.decisionQuery != nil {
		selected := request.Inputs["repository_decisions"]
		baseline["original_decision_context"] = value.Map{"version": 1, "query": request.decisionQuery, "selection": value.MustDigest(selected), "contents": decisionSelectionContents(selected)}
	}
	skill := request.Invocation.Skill
	if skill == "" {
		skill = "dk-workflows-go:leaf"
	}
	key := tasks.Key(d.Store.Subject, request.ID, skill, nil)
	entry, rows, err := d.Store.SourceEditState(key)
	if err != nil {
		return nil, nil, nil, err
	}
	ownedReads := value.Map{}
	var latest value.Map
	latestCurrent := false
	generation := value.MustDigest(entry["components"])
	for _, row := range rows {
		obs := value.Obj(row["observation"])
		if obs["disposition"] != "applied" && obs["disposition"] != "not-applied" {
			return nil, nil, nil, errors.New("managed task has an unresolved source effect")
		}
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		if intent["directory"] != d.Directory {
			return nil, nil, nil, errors.New("source effect directory changed")
		}
		if obs["disposition"] == "applied" {
			latest = intent
			latestCurrent = value.Obj(row["envelope"])["fingerprint"] == generation
			for _, raw := range value.List(intent["changes"]) {
				c := value.Obj(raw)
				ownedReads[value.String(c["path"])] = true
				if old := value.String(c["previous_path"]); old != "" {
					ownedReads[old] = true
				}
			}
			for _, raw := range value.List(value.Obj(intent["action"])["changes"]) {
				c := value.Obj(raw)
				ownedReads[value.String(c["path"])] = true
				for _, alias := range value.List(c["aliases"]) {
					ownedReads[value.String(alias)] = true
				}
			}
		}
	}
	if latest != nil {
		workspace := request.workspace
		if workspace == nil && request.implementation != nil {
			workspace = request.implementation.workspace
		}
		if _, err = verifyImplementationContinuation(ctx, d.Store, workspace, d.Directory, key, request, latest, tree.Resources, index); err != nil {
			return nil, nil, nil, err
		}
		scopeErr := verifyImplementationSourceScope(request, latest, tree.Resources, routes)
		if latestCurrent && scopeErr != nil && !request.sourceReassessment {
			return nil, nil, nil, scopeErr
		}
		if !latestCurrent || request.sourceReassessment && (scopeErr != nil || request.sourceReassessmentChanged) {
			// Capture a current candidate only after complete ownership proof. The
			// existing locked refresh path must still admit it before any invocation.
			baseline["owned_reads"] = ownedReads
			return resources, routes, baseline, nil
		}
		// Exact cumulative receipt proof preserves safety of unselected resources;
		// the separate source scope check prevents erasing affected sibling outputs.
		resources = value.Obj(latest["original_resources"])
		routes = value.Obj(latest["original_routes"])
		if resources == nil || routes == nil {
			return nil, nil, nil, fmt.Errorf("missing original source projection")
		}
		baseline["original_resources"], baseline["original_routes"] = resources, routes
		baseline["projection_anchor"] = latest
		delete(baseline, "original_decision_context")
		if original := value.Obj(latest["original_decision_context"]); original != nil {
			baseline["original_decision_context"] = original
		}
	}
	baseline["owned_reads"] = ownedReads
	return resources, routes, baseline, nil
}

func replaceSourceBytes(target string, data []byte, c policies.Change) error {
	temp, err := os.CreateTemp(filepath.Dir(target), ".workflow-edit-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = temp.Chmod(os.FileMode(c.AfterMode)); err == nil {
		_, err = temp.Write(data)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	before, mode, err := storage.ReadRegular(target, 8<<20)
	if err != nil {
		return err
	}
	if value.Hash(before) != c.Before || uint32(mode) != c.BeforeMode {
		return errors.New("source changed while preparing mode replacement")
	}
	return os.Rename(temp.Name(), target)
}

func compactSourceReceipt(receipt, intent value.Map) value.Map {
	out := value.Map{"effect_id": receipt["effect_id"], "disposition": receipt["disposition"], "receipt": receipt["receipt"], "before": value.MustDigest(intent["before"]), "after": value.MustDigest(receipt["tree"]), "index": value.MustDigest(receipt["index"]), "changes": intent["changes"]}
	if receipt["error"] != nil {
		out["error"] = receipt["error"]
	}
	return out
}
func (s *implementationSession) ownedRead(path string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownedReads[path]
}
func (s *implementationSession) ownedReadPaths() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := []string{}
	for p := range s.ownedReads {
		paths = append(paths, p)
	}
	return paths
}

func (s *implementationSession) ownedAbsent(path string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, present := value.Obj(s.baseline["tree"])[path]
	return s.ownedReads[path] && !present
}

// implementationOwnedSourceIntent returns original projection authority only
// after exact current full-mode source and index/history proof. A new pending
// intent may still be in its exact before state; it grants no output ownership.
func (r *Runtime) implementationOwnedSourceIntent(ctx context.Context, request Request) (value.Map, error) {
	if request.Role != "implementation" || r.Effects == nil {
		return nil, nil
	}
	skill := request.Invocation.Skill
	if skill == "" {
		skill = "dk-workflows-go:leaf"
	}
	entry, rows, err := r.Effects.SourceEditState(tasks.Key(r.Effects.Subject, request.ID, skill, nil))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	tree, err := sourceEffectTree(ctx, r.Directory)
	if err != nil {
		return nil, err
	}
	index, err := sourceIndexEvidence(ctx, r.Directory)
	if err != nil {
		return nil, err
	}
	var latest value.Map
	latestCurrent := false
	generation := value.MustDigest(entry["components"])
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		if intent["directory"] != r.Directory {
			return nil, errors.New("source decision projection directory changed")
		}
		switch value.Obj(row["observation"])["disposition"] {
		case "applied":
			latest = intent
			latestCurrent = value.Obj(row["envelope"])["fingerprint"] == generation
		case "not-applied":
		default:
			if !value.Equal(tree.Resources, intent["before"]) || !value.Equal(index, intent["index"]) {
				return nil, errors.New("pending source effect cannot project decision context")
			}
		}
	}
	if latest != nil {
		key := tasks.Key(r.Effects.Subject, request.ID, skill, nil)
		if _, err = verifyImplementationContinuation(ctx, r.Effects, r.Workspace, r.Directory, key, request, latest, tree.Resources, index); err != nil {
			return nil, err
		}
		if !latestCurrent {
			return nil, nil
		}
		if err = verifyImplementationSourceScope(request, latest, tree.Resources, nil); err != nil {
			if request.sourceReassessment {
				return nil, nil
			}
			return nil, err
		}
	}
	return latest, nil
}

// Cumulative ownership proves every byte, including unselected sources. It does
// not establish freshness of this task's consumed selection: a sibling effect
// within that selection must still invalidate the original assignment.
func verifyImplementationSourceScope(request Request, anchor, current, routes value.Map) error {
	before := value.Obj(anchor["after"])
	selected := sourcePaths(request)
	all := map[string]bool{}
	for path := range before {
		all[path] = true
	}
	for path := range current {
		all[path] = true
	}
	for path := range all {
		if value.Equal(before[path], current[path]) {
			continue
		}
		relevant := sourceSelected(path, selected)
		for logical, raw := range value.Obj(anchor["original_routes"]) {
			physical := value.String(raw)
			relevant = relevant || sourceSelected(logical, selected) && (path == physical || strings.HasPrefix(path, physical+"/"))
		}
		if relevant {
			return errors.New("accepted sibling effect changed consumed source scope; needs-refresh")
		}
	}
	for logical, physical := range value.Obj(anchor["original_routes"]) {
		if routed, exists := routes[logical]; exists && !value.Equal(routed, physical) {
			return errors.New("consumed source route changed; needs-refresh")
		}
	}
	return nil
}

func advanceImplementationIntegration(ctx context.Context, directory string, request Request, current, index value.Map) error {
	s := request.implementation
	if s == nil || s.workspace == nil || request.Binding == nil || request.Binding.Paths == nil || request.Binding.Inputs == nil || *request.Binding.Paths == nil || *request.Binding.Inputs == nil {
		return errors.New("active integration continuation requires explicit source-local bindings")
	}
	for _, key := range []string{"head", "base", "target", "feedback"} {
		if inputSelected(request, key) {
			return errors.New("active assignment consumed moving PR evidence; needs-refresh")
		}
	}
	var before gitstate.WorkspaceSnapshot
	raw, err := json.Marshal(s.baseline["workspace"])
	if err != nil || json.Unmarshal(raw, &before) != nil || before.Files == nil {
		return errors.New("active editor has no original workspace generation")
	}
	scopes := append([]string{}, (*request.Binding.Paths)...)
	for logical, physical := range value.Obj(s.baseline["original_routes"]) {
		if sourceSelected(logical, request.Binding.Paths) {
			scopes = append(scopes, value.String(physical))
		}
	}
	after, changed, err := s.workspace.IntegrationAdvance(ctx, before, scopes)
	if err != nil {
		return err
	}
	entries := value.Map{}
	for path, file := range after.Files {
		if len(file.Index) > 0 {
			entries[path] = file.Index
		}
	}
	expectedIndex := value.Map{"head": after.Head, "ref": after.Ref, "staged": after.Staged, "entries": entries}
	if !value.Equal(index, expectedIndex) {
		return errors.New("current index does not match accepted integration")
	}
	allowed := map[string]bool{}
	for _, path := range changed {
		allowed[path] = true
		for parent := filepath.ToSlash(filepath.Dir(path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
			if _, exists := value.Obj(s.baseline["tree"])[parent]; !exists {
				allowed[parent] = true
			}
		}
	}
	old := value.Obj(s.baseline["tree"])
	all := map[string]bool{}
	for path := range old {
		all[path] = true
	}
	for path := range current {
		all[path] = true
	}
	for path := range all {
		if value.Equal(old[path], current[path]) {
			continue
		}
		if !allowed[path] {
			return errors.New("source change lies outside accepted integration receipts")
		}
	}
	for path, file := range after.Files {
		resource := value.Obj(current[path])
		if file.Kind == "file" && (resource["sha256"] != file.Hash || resource["kind"] != "file" || file.Mode != nil && !value.Equal(resource["mode"], *file.Mode)) {
			return fmt.Errorf("current source differs from accepted integration postimage: %s", path)
		}
	}
	s.baseline["tree"] = current
	s.baseline["index"] = index
	s.baseline["workspace"] = after
	delete(s.baseline, "projection_anchor")
	return nil
}

// An accepted owned effect can precede a later disjoint integration. Preserve its
// immutable task artifact; project only a proven integration suffix from that
// exact workspace postimage, under the original consumed source/input scope.
func verifyImplementationContinuation(ctx context.Context, store *tasks.Store, workspace *gitstate.Workspace, directory, key string, request Request, anchor, tree, index value.Map) (integrated bool, err error) {
	originalErr := gitstate.VerifySourceEditContinuation(ctx, store, workspace, directory, key, anchor, tree, index)
	if originalErr == nil {
		return false, nil
	}
	rows, err := store.SourceEdits("")
	if err != nil {
		return false, errors.Join(originalErr, err)
	}
	found := false
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		if intent["directory"] != directory {
			continue
		}
		disposition := value.Obj(row["observation"])["disposition"]
		if disposition == "applied" && value.Equal(intent, anchor) {
			found = true
		}
		if disposition == "applied" || disposition == "not-applied" {
			continue
		}
		if row["key"] == key && value.Equal(tree, intent["before"]) && value.Equal(index, intent["index"]) {
			continue
		}
		return false, errors.Join(originalErr, errors.New("unresolved source effect blocks integration projection"))
	}
	if !found {
		return false, errors.Join(originalErr, errors.New("integration continuation lost original applied task artifact"))
	}
	candidate := request
	candidate.implementation = &implementationSession{workspace: workspace, baseline: value.Map{"tree": anchor["after"], "index": anchor["index"], "workspace": anchor["workspace_after"], "original_routes": anchor["original_routes"]}}
	if err := advanceImplementationIntegration(ctx, directory, candidate, tree, index); err != nil {
		return false, errors.Join(originalErr, err)
	}
	return true, nil
}
