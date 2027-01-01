package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Workflow retains only admission identities and references to immutable outcomes.
// Native originals, claims and budgets remain in their existing task manifests.
type Workflow struct{ Root string }
type Continuation struct {
	Retry        bool
	Recover      string
	RefreshCycle string // Retained controller authorization for targeted reassessment.
}
type continuationKey struct{}

func WithContinuation(ctx context.Context, c Continuation) context.Context {
	return context.WithValue(ctx, continuationKey{}, c)
}
func Continued(ctx context.Context) Continuation {
	c, _ := ctx.Value(continuationKey{}).(Continuation)
	return c
}

var workflowID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var workflowHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

func OpenWorkflow(loc storage.Locations, id, checkout string) (*Workflow, error) {
	if !workflowID.MatchString(id) {
		return nil, errors.New("invalid retained workflow id")
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	root, err = storage.ResolveExisting(filepath.Join(root, "plugin-runs", id))
	if err != nil {
		return nil, err
	}
	if checkout != "" {
		if err = storage.Outside(root, checkout); err != nil {
			return nil, err
		}
	}
	for p := root; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			return nil, errors.New("workflow state must remain outside Git checkouts")
		}
	}
	return &Workflow{Root: root}, nil
}

// CreateWorkflow is only for a new accepted run. Existing artifacts establish
// prior ownership/history, even if the control file itself has been lost.
func CreateWorkflow(ctx context.Context, loc storage.Locations, id, checkout string, admission ...AdmissionScope) (*Workflow, error) {
	if len(admission) > 1 {
		return nil, errors.New("one plugin admission scope permitted")
	}
	if len(admission) == 1 {
		if err := admission[0].Validate(id, checkout); err != nil {
			return nil, err
		}
	}
	w, err := OpenWorkflow(loc, id, checkout)
	if err != nil {
		return nil, err
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(w.Root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() != ".lock" && entry.Name() != ".control.lock" {
			return nil, errors.New("workflow already has retained history; control creation refused")
		}
	}
	initial := value.Map{"schema": 1, "state": "queued", "tasks": value.Map{}}
	if len(admission) == 1 {
		initial["go_plugin_admission"] = admission[0]
	}
	if err = storage.Write(filepath.Join(w.Root, "control.json"), initial); err != nil {
		return nil, err
	}
	return w, nil
}
func (w *Workflow) transaction(ctx context.Context, fn func(value.Map) error) error {
	return w.controlTransaction(ctx, true, fn)
}
func (w *Workflow) controlTransaction(ctx context.Context, write bool, fn func(value.Map) error) error {
	return w.controlTransactionChanged(ctx, write, false, fn)
}
func (w *Workflow) controlTransactionChanged(ctx context.Context, write, changedOnly bool, fn func(value.Map) error) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	return w.lockedControl(write, changedOnly, fn)
}

// lockedControl shares validation for blocking transactions and nonblocking
// policy status reads. The caller owns the control lock for the whole read.
func (w *Workflow) lockedControl(write, changedOnly bool, fn func(value.Map) error) error {
	path := filepath.Join(w.Root, "control.json")
	m, err := storage.Read(path)
	if err != nil {
		return err
	}
	if !value.Equal(m["schema"], 1) || !WorkflowState(value.String(m["state"])) || value.Obj(m["tasks"]) == nil {
		return errors.New("damaged workflow control; preserve retained evidence")
	}
	if cycle, exists := m["refresh_cycle"]; exists && !workflowID.MatchString(value.String(cycle)) {
		return errors.New("damaged retained refresh identity")
	}
	for _, raw := range value.Obj(m["tasks"]) {
		if err := validateWorkflowTask(value.Obj(raw)); err != nil {
			return err
		}
	}
	var before any
	if changedOnly {
		before = value.Clone(m)
	}
	if err = fn(m); err != nil {
		return err
	}
	if !write || changedOnly && value.Equal(before, m) {
		return nil
	}
	return storage.Write(path, m)
}
func WorkflowState(s string) bool {
	switch s {
	case "queued", "running", "blocked", "succeeded", "failed", "canceled", "interrupted":
		return true
	}
	return false
}
func WorkflowTransition(from, to string) error {
	legal := map[string][]string{"queued": {"running", "canceled", "interrupted"}, "running": {"succeeded", "blocked", "failed", "canceled", "interrupted"}, "blocked": {"queued", "canceled"}, "failed": {"queued", "canceled"}, "interrupted": {"queued", "canceled"}, "canceled": {"queued"}}
	if from == to && WorkflowState(from) {
		return nil
	}
	for _, next := range legal[from] {
		if to == next {
			return nil
		}
	}
	return fmt.Errorf("illegal workflow transition %s -> %s", from, to)
}
func (w *Workflow) Admit(ctx context.Context, identity string) error {
	return w.AdmitBound(ctx, identity, "")
}

// AdmitBound upgrades the exact legacy selector digest to its canonical form
// as part of admission. All subsequent continuations use the canonical form.
func (w *Workflow) AdmitBound(ctx context.Context, identity, legacy string) error {
	return w.transaction(ctx, func(m value.Map) error {
		if old := value.String(m["identity"]); old != "" && old != identity && old != legacy {
			return errors.New("retained workflow assignment or permissions changed; preserve original request")
		}
		if err := WorkflowTransition(value.String(m["state"]), "running"); err != nil {
			return err
		}
		m["identity"], m["state"] = identity, "running"
		return nil
	})
}
func (w *Workflow) Transition(ctx context.Context, state string) error {
	return w.transaction(ctx, func(m value.Map) error {
		if err := WorkflowTransition(value.String(m["state"]), state); err != nil {
			return err
		}
		m["state"] = state
		return nil
	})
}

// Check validates legal transitions and allowances before prerequisite work can
// invoke native discovery. It does not reserve an attempt or replace evidence.
func (w *Workflow) Check(ctx context.Context, id, identity string, controller bool, retryLimit int) (value.Map, error) {
	return w.check(ctx, id, identity, controller, retryLimit, false)
}

// CheckObservation permits identified live CI/feedback reads and suggestion
// actions whose own publication journal guards dispatch to continue after
// interruption. Other mutating controllers retain generic admission.
func (w *Workflow) CheckObservation(ctx context.Context, id, identity string) (value.Map, error) {
	return w.check(ctx, id, identity, true, -1, true)
}
func (w *Workflow) check(ctx context.Context, id, identity string, controller bool, retryLimit int, observe bool) (value.Map, error) {
	var row value.Map
	err := w.transaction(ctx, func(m value.Map) error {
		var err error
		row, _, err = checkWorkflowTask(ctx, m, id, identity, controller, retryLimit, true, observe)
		if row != nil {
			row = value.Clone(row).(value.Map)
		}
		return err
	})
	return row, err
}
func checkWorkflowTask(ctx context.Context, m value.Map, id, identity string, controller bool, retryLimit int, inspect, observe bool) (value.Map, int, error) {
	if m["state"] != "running" {
		return nil, retryLimit, fmt.Errorf("workflow is %s; no new work admitted", m["state"])
	}
	rows := value.Obj(m["tasks"])
	row := value.Obj(rows[id])
	if _, exists := rows[id]; exists && row == nil {
		return nil, retryLimit, errors.New("damaged retained task")
	}
	if row == nil {
		return nil, retryLimit, nil
	}
	if err := validateWorkflowTask(row); err != nil {
		return nil, retryLimit, err
	}
	if retryLimit >= 0 && row["retry_limit"] == nil {
		return nil, retryLimit, errors.New("missing retained local retry ceiling")
	}
	if prior, ok := row["retry_limit"]; ok && retryLimit >= 0 && value.Int(prior) < retryLimit {
		retryLimit = value.Int(prior)
	}
	if row["identity"] != identity {
		return nil, retryLimit, errors.New("retained task assignment changed; original evidence remains available")
	}
	switch row["state"] {
	case "succeeded":
		return row, retryLimit, nil
	case "running", "interrupted":
		if !(observe && liveObservation(row)) && (controller || !inspect && Continued(ctx).Recover == "") {
			return nil, retryLimit, errors.New("interrupted task requires reconciliation of retained native or external effects")
		}
	case "blocked":
		if !Continued(ctx).Retry && (controller || Continued(ctx).Recover == "") && !(inspect && !controller && value.Text(value.Obj(row["consumed"])["managed_key"])) {
			return nil, retryLimit, errors.New("blocked task requires explicit retry or a matching native recovery claim")
		}
	default:
		return nil, retryLimit, errors.New("invalid retained task transition")
	}
	if retryLimit >= 0 && value.Int(row["retries"]) >= retryLimit {
		return nil, retryLimit, errors.New("task retry allowance exhausted")
	}
	return row, retryLimit, nil
}

func validateWorkflowTask(row value.Map) error {
	if row == nil || !value.Text(row["identity"]) || value.Obj(row["consumed"]) == nil {
		return errors.New("damaged retained task identity or consumed evidence")
	}
	if !value.Equal(row["retries"], value.Int(row["retries"])) || value.Int(row["retries"]) < 0 {
		return errors.New("damaged retained retry count")
	}
	if limit, exists := row["retry_limit"]; exists {
		if !value.Equal(limit, value.Int(limit)) || value.Int(limit) < 0 || value.Int(row["retries"]) > value.Int(limit) {
			return errors.New("damaged retained local retry ceiling")
		}
	} else if value.Obj(row["consumed"])["native_receipt_required"] == true {
		return errors.New("missing retained local retry ceiling")
	}
	attempts, ok := row["attempts"].([]any)
	if !ok || attempts == nil {
		return errors.New("damaged retained attempt history")
	}
	for _, raw := range append([]any{row}, attempts...) {
		attempt := value.Obj(raw)
		if auth := value.Obj(attempt["authorization"]); auth != nil {
			if cycle, exists := auth["refresh_cycle"]; exists && cycle != "" && !workflowID.MatchString(value.String(cycle)) {
				return errors.New("damaged retained refresh authorization")
			}
		}
		switch attempt["state"] {
		case "running", "interrupted":
		case "blocked", "succeeded":
			if attempt["result"] == nil {
				return errors.New("missing retained attempt result")
			}
		default:
			return errors.New("damaged retained attempt state")
		}
		if result := attempt["result"]; result != nil {
			ref := value.Obj(result)
			hash := value.String(ref["hash"])
			if !workflowHash.MatchString(hash) || ref["file"] != hash+".json" {
				return errors.New("damaged retained attempt result reference")
			}
		}
		if native := attempt["native_result"]; native != nil && value.Obj(native) == nil {
			return errors.New("damaged retained attempt native reference")
		}
	}
	return nil
}

// Begin atomically rechecks admission after preparation and pins the evidence
// actually consumed by the leaf. Original outcomes remain immutable references.
func (w *Workflow) Begin(ctx context.Context, id, identity string, controller bool, retryLimit int, evidence ...value.Map) (json.RawMessage, error) {
	return w.begin(ctx, id, identity, controller, retryLimit, false, evidence...)
}

// BeginObservation refreshes a live gate or journal-guarded action while retaining its previous
// immutable outcome. It does not replenish native retries or observation time.
func (w *Workflow) BeginObservation(ctx context.Context, id, identity string, evidence value.Map) (json.RawMessage, error) {
	return w.begin(ctx, id, identity, true, -1, true, evidence)
}
func (w *Workflow) begin(ctx context.Context, id, identity string, controller bool, retryLimit int, observe bool, evidence ...value.Map) (json.RawMessage, error) {
	var saved json.RawMessage
	err := w.transaction(ctx, func(m value.Map) error {
		row, limit, err := checkWorkflowTask(ctx, m, id, identity, controller, retryLimit, false, observe)
		if err != nil {
			return err
		}
		retryLimit = limit
		consumed := value.Map{}
		if len(evidence) > 0 {
			consumed = evidence[0]
		}
		if row != nil {
			if len(evidence) > 0 && !value.Equal(row["consumed"], consumed) {
				return errors.New("retained task inputs changed; original evidence remains available")
			}
			if row["state"] == "succeeded" {
				b, err := w.Outcome(row)
				if err != nil {
					return err
				}
				if !observe {
					saved = b
					return nil
				}
			}
		}
		attempts := []any{}
		retries := 0
		if row != nil {
			attempts = append(value.List(row["attempts"]), value.Map{"state": row["state"], "result": row["result"], "native_result": row["native_result"]})
			retries = value.Int(row["retries"])
			if retryLimit >= 0 {
				retries++
			}
		}
		next := value.Map{"identity": identity, "state": "running", "retries": retries, "attempts": attempts, "consumed": consumed}
		if len(evidence) > 1 {
			next["native_before"] = evidence[1]
			next["authorization"] = value.Map{"retry": Continued(ctx).Retry, "recover": Continued(ctx).Recover}
		}
		if retryLimit >= 0 {
			next["retry_limit"] = retryLimit
		}
		value.Obj(m["tasks"])[id] = next
		return nil
	})
	return saved, err
}
func (w *Workflow) Finish(ctx context.Context, id string, outcome []byte, complete, interrupted bool, native ...value.Map) error {
	return w.transaction(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["tasks"])[id])
		if row == nil || row["state"] != "running" && !(len(native) > 1 && (row["state"] == "interrupted" || row["state"] == "blocked")) {
			return errors.New("task is not running")
		}
		if len(native) > 1 {
			claim := value.String(native[1]["claim"])
			if claim == "" || row["native_claim"] != claim {
				return errors.New("terminal native ownership changed")
			}
		}
		// Outcome artifacts contain normalized results, never conversations. The
		// control row references their bytes; later attempts never overwrite them.
		name := value.Hash(outcome) + ".json"
		path := filepath.Join(w.Root, "outcomes", name)
		if previous, err := os.ReadFile(path); err == nil {
			if !bytes.Equal(previous, outcome) {
				return errors.New("immutable workflow outcome collision")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err = storage.Atomic(path, outcome); err != nil {
			return err
		}
		row["result"] = value.Map{"file": name, "hash": value.Hash(outcome)}
		if len(native) > 0 && native[0] != nil {
			row["native_result"] = native[0]
		}
		row["state"] = "blocked"
		if complete {
			row["state"] = "succeeded"
		} else if interrupted {
			row["state"] = "interrupted"
		}
		return nil
	})
}

// Resume is an explicit user continuation, never an automatic stale-lock replay.
func (w *Workflow) Resume(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(w.Root, "control.json")); err != nil {
		return errors.New("missing workflow checkpoints; retain effects for reconciliation")
	}
	return w.transaction(ctx, func(m value.Map) error {
		state := value.String(m["state"])
		if state == "running" {
			m["state"] = "interrupted"
			state = "interrupted"
		}
		if state == "queued" {
			return nil
		}
		if err := WorkflowTransition(state, "queued"); err != nil && !(state == "succeeded" && hasLiveChecks(m)) {
			return err
		}
		m["state"] = "queued"
		return nil
	})
}

func hasLiveChecks(m value.Map) bool {
	for _, raw := range value.Obj(m["tasks"]) {
		row := value.Obj(raw)
		if liveObservation(row) || value.Obj(row["consumed"])["freshness_required"] == true {
			return true
		}
	}
	return false
}

func liveObservation(row value.Map) bool {
	kind := value.Obj(row["consumed"])["live_check"]
	return kind == "approvers" || kind == "alternatives" || kind == "configuration" || kind == "ci" || kind == "feedback" || kind == "suggestion" || kind == "fork-ci" || kind == "finalizer" || kind == "readiness"
}

// RequiresLiveChecks requires engine reentry for live observations and consumed
// semantic evidence. Historical output alone cannot establish current readiness.
func (w *Workflow) RequiresLiveChecks(ctx context.Context) (bool, error) {
	var live bool
	err := w.transaction(ctx, func(m value.Map) error { live = hasLiveChecks(m); return nil })
	return live, err
}

func IsContinuation(ctx context.Context) bool { return ctx.Value(continuationKey{}) != nil }

// FinishRun retains a terminal output reference before the transport envelope is
// written. A crash in that gap can return the original result without executing.
func (w *Workflow) FinishRun(ctx context.Context, state string, outcome []byte) error {
	return w.transaction(ctx, func(m value.Map) error {
		if err := WorkflowTransition(value.String(m["state"]), state); err != nil {
			return err
		}
		if state == "succeeded" {
			name := value.Hash(outcome) + ".json"
			path := filepath.Join(w.Root, "outcomes", name)
			if previous, err := os.ReadFile(path); err == nil {
				if !bytes.Equal(previous, outcome) {
					return errors.New("immutable workflow outcome collision")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			} else if err = storage.Atomic(path, outcome); err != nil {
				return err
			}
			m["result"] = value.Map{"file": name, "hash": value.Hash(outcome)}
		}
		m["state"] = state
		return nil
	})
}
func (w *Workflow) Completed(ctx context.Context) (json.RawMessage, error) {
	unlock, err := storage.Lock(ctx, filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	m, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		return nil, err
	}
	if !value.Equal(m["schema"], 1) || !WorkflowState(value.String(m["state"])) {
		return nil, errors.New("damaged workflow control")
	}
	if m["state"] != "succeeded" {
		return nil, nil
	}
	ref := value.Obj(m["result"])
	name := value.String(ref["file"])
	if name == "" || filepath.Base(name) != name {
		return nil, errors.New("missing terminal workflow result")
	}
	b, err := os.ReadFile(filepath.Join(w.Root, "outcomes", name))
	if err != nil {
		return nil, err
	}
	if value.Hash(b) != ref["hash"] || !json.Valid(b) {
		return nil, errors.New("damaged terminal workflow result")
	}
	return b, nil
}

func (w *Workflow) ValidateManagedOriginals(ctx context.Context, stores ...*Store) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	m, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		return err
	}
	if !value.Equal(m["schema"], 1) || value.Obj(m["tasks"]) == nil {
		return errors.New("damaged workflow control")
	}
	// Managed keys include the store subject. Resolve each retained reference
	// only in the subject where that exact key was admitted.
	manifests := make([]value.Map, len(stores))
	for _, raw := range value.Obj(m["tasks"]) {
		row := value.Obj(raw)
		if row["state"] != "succeeded" {
			continue
		}
		consumed := value.Obj(row["consumed"])
		key := value.String(consumed["managed_key"])
		if key == "" {
			continue
		}
		found := false
		for i, store := range stores {
			if manifests[i] == nil {
				manifests[i], err = store.Read()
				if err != nil {
					return err
				}
			}
			entry := value.Obj(value.Obj(manifests[i]["entries"])[key])
			if entry == nil {
				continue
			}
			if err := store.validateOriginal(entry, value.Obj(row["native_result"]), value.String(consumed["completion_contract"])); err != nil {
				return err
			}
			found = true
			break
		}
		if !found {
			return errors.New("original managed result reference changed")
		}
	}
	return nil
}

// NativeAdmission must commit before the managed worker may launch a model.
// Its absence can prove pre-admission only together with the saved entry hash.
func (w *Workflow) NativeAdmission(ctx context.Context, id, key, claim string) error {
	return w.transaction(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["tasks"])[id])
		if m["state"] != "running" || row["state"] != "running" || value.Obj(row["consumed"])["managed_key"] != key || claim == "" {
			return errors.New("native admission is no longer authorized")
		}
		row["native_claim"] = claim
		return nil
	})
}
func (w *Workflow) ContinueBeforeAdmission(ctx context.Context, id string, consumed value.Map) error {
	return w.transaction(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["tasks"])[id])
		if m["state"] != "running" || (row["state"] != "running" && row["state"] != "interrupted" && row["state"] != "blocked") || row["native_claim"] != nil || !value.Equal(row["consumed"], consumed) || row["native_before"] == nil {
			return errors.New("pre-admission checkpoint changed")
		}
		row["state"] = "running"
		return nil
	})
}

func ContinuationCapture(ctx context.Context, directory string, execution value.Map) (Capture, error) {
	source, err := ContinuationResourceContext(ctx, directory)
	if err != nil {
		return Capture{}, err
	}
	cacheable := value.Text(execution["provider"]) && value.Text(execution["model"]) && value.Text(execution["contract"])
	return Capture{Fingerprint: value.MustDigest(value.Map{"source": source, "execution": execution}), Cacheable: cacheable}, nil
}

// Outcome loads the exact normalized artifact; native originals require their
// separate receipt references and validation before semantic reuse.
func (w *Workflow) Outcome(row value.Map) (json.RawMessage, error) {
	ref := value.Obj(row["result"])
	name := value.String(ref["file"])
	if name == "" || filepath.Base(name) != name {
		return nil, errors.New("damaged workflow result reference")
	}
	raw, err := os.ReadFile(filepath.Join(w.Root, "outcomes", name))
	if err != nil {
		return nil, err
	}
	if value.Hash(raw) != ref["hash"] || !json.Valid(raw) {
		return nil, errors.New("damaged workflow outcome")
	}
	return raw, nil
}
func (w *Workflow) ValidateLocalOriginals(ctx context.Context, loc storage.Locations) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	m, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		return err
	}
	if !value.Equal(m["schema"], 1) || value.Obj(m["tasks"]) == nil {
		return errors.New("damaged workflow control")
	}
	for id, raw := range value.Obj(m["tasks"]) {
		row := value.Obj(raw)
		if row["state"] != "succeeded" || value.Obj(row["consumed"])["native_receipt_required"] != true {
			continue
		}
		original, err := w.Outcome(row)
		if err != nil {
			return err
		}
		out, err := value.Object(original)
		if err != nil {
			return err
		}
		if _, err = ValidateNativeReceipt(ctx, loc, id, value.Obj(out["native_evidence"])); err != nil {
			return err
		}
	}
	return nil
}

// PolicyControl extends the existing transaction; policies own their typed
// validation. Returning an error preserves the complete prior record.
func (w *Workflow) PolicyControl(ctx context.Context, fn func(value.Map) error) error {
	// Repeated admission/acceptance commonly observes an unchanged policy or
	// answer. Keep the lock/validation but avoid rewriting and syncing all
	// ancestors when no retained evidence changed. New evidence is still durable.
	return w.controlTransactionChanged(ctx, true, true, fn)
}

// InspectPolicies validates and reads the existing control without rewriting it.
func (w *Workflow) InspectPolicies(ctx context.Context, fn func(value.Map) error) error {
	return w.controlTransaction(ctx, false, fn)
}

// TryInspectPolicies reads a fully validated control snapshot without waiting
// for another transaction. Unavailable evidence is an error, never an empty set.
func (w *Workflow) TryInspectPolicies(ctx context.Context, fn func(value.Map) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unlock, err := storage.TryLock(filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	return w.lockedControl(false, false, fn)
}

// ReadAdmission observes one atomically written control without creating locks
// or changing state. It validates the same retained shape as locked operations;
// the snapshot grants no task admission or recovery permission.
func (w *Workflow) ReadAdmission(ctx context.Context) (value.Map, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var snapshot value.Map
	err := w.lockedControl(false, false, func(v value.Map) error { snapshot = value.Clone(v).(value.Map); return nil })
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return snapshot, nil
}
