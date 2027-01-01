// Package publication owns durable, at-most-once mutation intent and recovery.
package publication

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Journal struct {
	Root      string
	ReviewAPI github.API
	hostEnv   func(string) string
}

func normalizedTarget(target string) string {
	u, e := url.Parse(target)
	if e == nil && u.Scheme == "https" && u.Fragment == "" && u.RawQuery == "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) == 4 && parts[2] == "pull" {
			return strings.ToLower(strings.TrimRight(target, "/"))
		}
	}
	return target
}

type Diagnostic struct {
	Code      string
	Operation string
	Err       error
}

func (d *Diagnostic) Error() string {
	if d.Err != nil {
		return fmt.Sprintf("%s: %s: %v", d.Code, d.Operation, d.Err)
	}
	return fmt.Sprintf("%s: %s", d.Code, d.Operation)
}
func (d *Diagnostic) RecoveryCondition() (string, string) {
	switch d.Code {
	case "publication_uncertain", "publication_not_ready", "fresh_preparation_required", "publication_not_dispatched", "artifact_storage":
		return d.Code, d.Operation
	default:
		return "unclassified_failure", d.Operation
	}
}

func (d *Diagnostic) Unwrap() error { return d.Err }
func New(loc storage.Locations, checkout string) (Journal, error) {
	root, e := loc.Path("operations")
	if e != nil {
		return Journal{}, e
	}
	root, e = storage.PrivateRoot(root, checkout)
	if e != nil {
		return Journal{}, e
	}
	return Journal{Root: root, hostEnv: loc.Env}, nil
}
func (j Journal) owned(path string) (string, error) {
	p, e := storage.ResolveExisting(path)
	if e != nil {
		return "", e
	}
	rel, e := filepath.Rel(j.Root, p)
	if e != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("operation must remain in private publication storage")
	}
	return p, nil
}
func (j Journal) Load(path string) (value.Map, error) {
	path, e := j.owned(path)
	if e != nil {
		return nil, e
	}
	m, e := storage.Read(path)
	if e != nil {
		return nil, e
	}
	request := value.Obj(m["request"])
	status := value.String(m["status"])
	if !value.Equal(m["schema_version"], 1) || !value.Text(m["operation_id"]) || len(request) != 4 || !value.Text(request["kind"]) || !value.Text(request["target"]) || value.Obj(request["expected"]) == nil || value.Obj(request["approved"]) == nil || m["request_hash"] != value.MustDigest(request) || (status != "prepared" && status != "pending" && status != "verified" && status != "not_applied") {
		return nil, errors.New("invalid or changed prepared publication")
	}
	repair := request["kind"] == "ci-repair-push" || request["kind"] == "fix-repair-push"
	if status == "not_applied" && (request["kind"] == "integration-push" || request["kind"] == "initial-push" || (repair || request["kind"] == "push") && m["pre_dispatch_stop"] == nil) {
		proof := value.Obj(m["no_effect"])
		if !value.Equal(proof["version"], 1) || len(proof) != 2 || m["response"] == nil || m["receipt"] == nil || proof["digest"] != value.MustDigest(value.Map{"intent": m["intent"], "response": m["response"], "receipt": m["receipt"]}) {
			return nil, errors.New("integration no-effect evidence missing or changed")
		}
	}
	if proof, ok := m["pre_dispatch_stop"]; ok {
		if status != "not_applied" || m["response"] != nil || m["receipt"] != nil || proof != m["request_hash"] || m["intent"] == nil {
			return nil, errors.New("publication pre-dispatch stop evidence missing or changed")
		}
	}
	if kind := request["kind"]; nativePublication(kind) {
		if raw, present := m["response"]; present && raw != nil {
			ref := value.Obj(raw)
			if len(ref) != 2 || !value.Equal(ref["native_result_version"], 1) || !value.Text(ref["digest"]) {
				return nil, errors.New("initial native response reference malformed or newer")
			}
		}

		if status == "verified" {
			original := value.Obj(m["original_receipt"])
			if m["receipt"] == nil || len(original) != 3 || !value.Equal(original["version"], 1) || original["receipt"] == nil || original["digest"] != value.MustDigest(original["receipt"]) {
				return nil, errors.New("initial publication original receipt missing or changed")
			}
		}
	}
	if status == "not_applied" && (request["kind"] == "initial-draft" || request["kind"] == "ci-approve") {
		retired := value.Obj(m["unsent_retirement"])
		if len(retired) != 3 || !value.Equal(retired["version"], 1) || retired["request_hash"] != m["request_hash"] || retired["reason"] != "intended head/base superseded before dispatch" || m["intent"] != nil || m["response"] != nil {
			return nil, errors.New("unsent retirement proof missing or changed")
		}
	}
	if request["kind"] == "ci-approve" {
		if err := checkForkPreparations(m, request); err != nil {
			return nil, err
		}
	}
	argv := value.List(m["reconcile_argv"])
	if len(argv) == 0 {
		return nil, errors.New("publication reconciliation command missing")
	}
	for _, arg := range argv {
		if !value.Text(arg) {
			return nil, errors.New("invalid publication reconciliation command")
		}
	}
	if intent, ok := m["intent"]; ok {
		expected := value.Map{"operation_id": m["operation_id"], "request_hash": m["request_hash"]}
		if status == "prepared" || !value.Equal(intent, expected) {
			return nil, errors.New("retained publication intent changed")
		}
	} else if status == "pending" {
		return nil, errors.New("pending publication intent missing")
	}
	return m, nil
}

// LoadFor rejects conflicting caller context before returning a retained
// operation for display or read-only recovery.
func (j Journal) LoadFor(path, kind, target string) (value.Map, error) {
	m, err := j.Load(path)
	if err != nil {
		return nil, err
	}
	request := value.Obj(m["request"])
	if kind != "" && request["kind"] != kind || target != "" && request["target"] != normalizedTarget(target) {
		return nil, errors.New("publication kind or target conflicts with the retained operation")
	}
	return m, nil
}

func (j Journal) Operations(target string) ([]value.Map, error) {
	var results []value.Map
	root := j.Root
	if target != "" {
		target = normalizedTarget(target)
		root = filepath.Join(root, value.MustDigest(target))
	}
	e := filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
		if errors.Is(e, os.ErrNotExist) && path == root {
			return nil
		}
		if e != nil {
			return e
		}
		if d.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		m, e := j.Load(path)
		if e != nil {
			return fmt.Errorf("damaged publication evidence at %s: %w", path, e)
		}
		if target == "" || strings.EqualFold(value.String(value.Obj(m["request"])["target"]), target) {
			m["operation"] = path
			results = append(results, m)
		}
		return nil
	})
	return results, e
}
func (j Journal) Prepare(ctx context.Context, kind, target string, expected, approved value.Map) (value.Map, error) {
	if !value.Text(kind) || filepath.Base(kind) != kind || expected == nil || approved == nil {
		return nil, errors.New("kind, expected inputs and authorization required")
	}
	target = normalizedTarget(target)
	if !value.Text(target) {
		return nil, errors.New("publication target required")
	}
	if kind == "ci-approve" && (len(expected) != 1 || !value.Text(expected["review"])) {
		return nil, errors.New("fork approval requires a review reference")
	}
	if kind == "ci-rerun" && approved["diagnosis"] != nil {
		approved = value.Clone(approved).(value.Map)
	}
	request := value.Map{"kind": kind, "target": target, "expected": expected, "approved": approved}
	digest := value.MustDigest(request)
	// These addresses and lock ordering are shared with the Python runtime.
	scope := filepath.Join(j.Root, value.MustDigest(target))
	if resolved, e := j.owned(scope); e != nil || resolved != scope {
		return nil, errors.Join(e, errors.New("publication scope must be a private directory"))
	}
	unlock, e := storage.Lock(ctx, filepath.Join(scope, ".prepare.lock"))
	if e != nil {
		return nil, e
	}
	defer unlock()
	dispatch, e := storage.Lock(ctx, filepath.Join(scope, ".dispatch.lock"))
	if e != nil {
		return nil, e
	}
	defer dispatch()
	existing, e := j.Operations(target)
	if e != nil {
		return nil, e
	}
	if kind == "ci-rerun" && approved["diagnosis"] != nil {
		if _, supplied := approved["preparations_digest"]; supplied {
			return nil, errors.New("retry preparation history is journal-owned")
		}
		account, err := retryAccountFor(existing, approved)
		if err != nil {
			return nil, err
		}
		for _, row := range existing {
			if row["status"] != "pending" {
				continue
			}
			req := value.Obj(row["request"])
			a := value.Obj(req["approved"])
			if req["kind"] == kind && a["diagnosis"] != nil && a["head"] == approved["head"] && value.Equal(a["run_id"], approved["run_id"]) && value.Equal(a["attempt"], approved["attempt"]) {
				return row, nil
			}
			return nil, &Diagnostic{"publication_uncertain", value.String(row["operation"]), nil}
		}
		prior, err := reserveRetry(account, request)
		if prior != nil || err != nil {
			return prior, err
		}
	}
	for _, m := range existing {
		prior := value.Obj(m["request"])
		if authority := value.Obj(approved["publication_authority"]); authority != nil && value.Equal(value.Obj(prior["approved"])["publication_authority"], authority) {
			return m, nil
		}
		if j.Blocks(ctx, m, kind) {
			return nil, &Diagnostic{"publication_uncertain", value.String(m["operation"]), nil}
		}
		if kind == "ci-approve" && prior["kind"] == kind {
			a := value.Obj(prior["approved"])
			if value.Equal(a["run_id"], approved["run_id"]) && value.Equal(a["attempt"], approved["attempt"]) {
				// The target dispatch lock excludes a concurrent send. Retire
				// only a stale, unsent approval. An intent remains send-once.
				if m["status"] == "not_applied" {
					continue
				}
				if m["status"] != "prepared" {
					return m, nil
				}
				if value.Equal(a["pull"], approved["pull"]) {
					return refreshForkApproval(m, request)
				}
				if m["intent"] != nil || m["response"] != nil || m["receipt"] != nil {
					return nil, errors.New("fork approval may have been dispatched")
				}
				path := value.String(m["operation"])
				delete(m, "operation")
				if err := retireUnsent(path, m); err != nil {
					return nil, err
				}
			}
		}
		if m["status"] == "prepared" && m["request_hash"] == digest {
			return m, nil
		}
	}
	if e = j.linkReplacement(ctx, approved, ""); e != nil {
		return nil, e
	}
	directory, e := os.MkdirTemp(scope, "workflow-")
	if e != nil {
		return nil, e
	}
	path := filepath.Join(directory, kind+"-"+tasks.ID()+".json")
	m := value.Map{"schema_version": 1, "operation_id": tasks.ID(), "request": request, "request_hash": digest, "status": "prepared", "reconcile_argv": []any{"dk-workflows", "publication", "reconcile", "--operation", path}}
	if kind == "ci-rerun" && approved["diagnosis"] != nil {
		m["reconcile_argv"] = retryReconcileArgs(target, path, approved)
	}
	if kind == "create-issue" || kind == "update-issue" {
		m["reconcile_argv"] = []any{"dk-workflows", "issue", "reconcile", "--repository", target, "--operation", path}
	}
	if kind == "commit-suggestion" || kind == "dismiss-suggestion" {
		m["reconcile_argv"] = []any{"dk-workflows", "suggestion", "reconcile", "--operation", path}
	}
	if kind == "request-review" {
		m["created_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		m["origin"] = reviewOrigin(j.hostEnv)
	}
	if e = storage.Write(path, m); e != nil {
		return nil, e
	}
	if e = j.linkReplacement(ctx, approved, path); e != nil {
		return nil, e
	}
	m["operation"] = path
	return m, nil
}

// NoEffectError is a trusted adapter observation of an authoritative no-effect
// outcome. It never authorizes replay; a later effect requires fresh preparation.
type NoEffectError struct{ Evidence value.Map }

func (e *NoEffectError) Error() string { return "original conditional publication proved not applied" }

// Only a check known to have returned before calling a mutating API may use
// this disposition. Transport or server failures always remain uncertain.
type notDispatchedError struct{ err error }

// BeforeDispatch records a local refusal proved to precede any mutating call.
// It must never wrap an error returned by a mutating transport.
func BeforeDispatch(err error) error { return &notDispatchedError{err} }

func (e *notDispatchedError) Error() string { return e.err.Error() }
func (e *notDispatchedError) Unwrap() error { return e.err }

type Publisher interface {
	Check(context.Context, value.Map, bool) error
	Send(context.Context, value.Map) (any, error)
	Observe(context.Context, value.Map) (any, error)
}

func (j Journal) Execute(ctx context.Context, path string, p Publisher, reconcile bool) (value.Map, error) {
	if p == nil {
		return nil, errors.New("publication adapter required")
	}
	path, e := j.owned(path)
	if e != nil {
		return nil, e
	}
	dispatch, e := storage.Lock(ctx, filepath.Join(filepath.Dir(filepath.Dir(path)), ".dispatch.lock"))
	if e != nil {
		return nil, e
	}
	defer dispatch()
	unlock, e := storage.Lock(ctx, path+".lock")
	if e != nil {
		return nil, e
	}
	defer unlock()
	m, e := j.Load(path)
	if e != nil {
		return nil, e
	}
	status := value.String(m["status"])
	if status == "pending" && value.Obj(m["request"])["kind"] == "request-review" && m["review_request_disposition"] != nil {
		d, err := j.currentReviewDecision(ctx, m)
		if err != nil {
			return nil, &Diagnostic{"publication_uncertain", path, err}
		}
		return disposedReview(path, d), nil
	}
	var nativeResponse any
	if kind := value.Obj(m["request"])["kind"]; nativePublication(kind) && status != "prepared" {
		result, err := j.nativeResult(path, m)
		if err != nil {
			return nil, &Diagnostic{"publication_uncertain", path, err}
		}
		if result == nil && m["response"] != nil {
			return nil, &Diagnostic{"publication_uncertain", path, errors.New("initial original native response proof missing")}
		}
		if result != nil {
			if m["response"] != nil && !value.Equal(m["response"], nativeReference(result)) {
				return nil, &Diagnostic{"publication_uncertain", path, errors.New("original native response changed")}
			}
			nativeResponse = result
			m["response"] = nativeReference(result)
		}
	}
	adapterOperation := func() value.Map {
		if nativeResponse == nil {
			return m
		}
		copy := value.Clone(m).(value.Map)
		copy["response"] = nativeResponse
		return copy
	}
	if reconcile && status == "prepared" {
		return nil, &Diagnostic{"publication_not_dispatched", path, nil}
	}
	if status == "prepared" && !reconcile {
		others, e := j.Operations(value.String(value.Obj(m["request"])["target"]))
		if e != nil {
			return nil, e
		}
		for _, other := range others {
			if other["operation"] != path && j.Blocks(ctx, other, value.String(value.Obj(m["request"])["kind"])) {
				return nil, &Diagnostic{"publication_uncertain", value.String(other["operation"]), nil}
			}
		}
	}
	if status == "not_applied" {
		if reconcile {
			return value.Map{"operation": path, "status": status, "reused": true}, nil
		}
		return nil, &Diagnostic{"fresh_preparation_required", path, nil}
	}
	fail := func(code, phase string, err error) (value.Map, error) {
		field := "failure"
		if phase == "reconcile" {
			field = "reconciliation_failure"
		}
		if m[field] == nil || field == "reconciliation_failure" {
			failure := value.Map{"message": "publication operation failed", "phase": phase, "observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
			if value.Obj(m["request"])["kind"] == "request-review" {
				reviewFailure(failure, err)
			}
			m[field] = failure
		}
		_ = storage.Write(path, m)
		return nil, &Diagnostic{code, path, err}
	}
	receipt := func(reused bool) (value.Map, error) {
		observed, e := p.Observe(ctx, adapterOperation())
		if e != nil {
			noEffect, proven := e.(*NoEffectError)
			if m["status"] == "pending" && (value.Obj(m["request"])["kind"] == "push" || value.Obj(m["request"])["kind"] == "integration-push" || value.Obj(m["request"])["kind"] == "initial-push" || value.Obj(m["request"])["kind"] == "ci-repair-push" || value.Obj(m["request"])["kind"] == "fix-repair-push") && m["response"] != nil && proven && noEffect.Evidence != nil {
				m["receipt"] = noEffect.Evidence
				m["no_effect"] = value.Map{"version": 1, "digest": value.MustDigest(value.Map{"intent": m["intent"], "response": m["response"], "receipt": m["receipt"]})}
				m["status"] = "not_applied"
				if err := storage.Write(path, m); err != nil {
					return nil, &Diagnostic{"artifact_storage", path, err}
				}
				return value.Map{"operation": path, "status": "not_applied", "reused": true, "receipt": noEffect.Evidence}, nil
			}
			if m["status"] == "verified" {
				return fail("publication_not_ready", "reconcile", e)
			}
			return fail("publication_uncertain", "reconcile", e)
		}
		if kind := value.Obj(m["request"])["kind"]; nativePublication(kind) && m["original_receipt"] == nil {
			m["original_receipt"] = value.Map{"version": 1, "digest": value.MustDigest(observed), "receipt": observed}
		}
		m["receipt"] = observed
		m["status"] = "verified"
		if e = storage.Write(path, m); e != nil {
			return nil, &Diagnostic{"artifact_storage", path, e}
		}
		if e = p.Check(ctx, m, true); e != nil {
			phase := "check"
			if reused {
				phase = "reconcile"
			}
			return fail("publication_not_ready", phase, github.ResidualRace(e))
		}
		return value.Map{"operation": path, "status": "verified", "reused": reused, "receipt": observed}, nil
	}
	if status == "pending" || status == "verified" || reconcile {
		return receipt(true)
	}
	if e = j.linkReplacement(ctx, value.Obj(value.Obj(m["request"])["approved"]), path); e != nil {
		return nil, e
	}
	if e = p.Check(ctx, m, false); e != nil {
		return nil, &Diagnostic{"publication_not_ready", path, e}
	}
	if e = servicepolicy.Dispatch(ctx, value.Obj(m["request"])); e != nil {
		return nil, &Diagnostic{"publication_not_ready", path, e}
	}
	if value.Obj(m["request"])["kind"] == "request-review" {
		m["dispatch_started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	m["status"] = "pending"
	m["intent"] = value.Map{"operation_id": m["operation_id"], "request_hash": m["request_hash"]}
	if e = storage.Write(path, m); e != nil {
		return nil, &Diagnostic{"artifact_storage", path, e}
	}
	response, e := p.Send(ctx, m)
	var stopped *notDispatchedError
	if response == nil && errors.As(e, &stopped) {
		m["status"], m["pre_dispatch_stop"] = "not_applied", m["request_hash"]
		if saveErr := storage.Write(path, m); saveErr != nil {
			return nil, &Diagnostic{"publication_uncertain", path, errors.Join(e, saveErr)}
		}
		return nil, &Diagnostic{"publication_not_ready", path, e}
	}
	if kind := value.Obj(m["request"])["kind"]; nativePublication(kind) {
		native, readErr := j.nativeResult(path, m)
		if readErr != nil {
			return nil, &Diagnostic{"publication_uncertain", path, errors.Join(e, readErr)}
		}
		if native != nil {
			nativeResponse = native
			response = nativeReference(native)
		}
	}
	// Native failures can still return authoritative command/response evidence.
	// Retain it before reporting uncertainty; a failed send never authorizes replay.
	if response != nil && value.Obj(m["request"])["kind"] == "request-review" {
		// Reviewer replies can include unrelated private PR metadata. The
		// receipt is established from the requested recipients and timeline.
		if raw, err := value.Canonical(response); err == nil {
			response = value.Map{"sha256": value.Hash(raw), "length": len(raw)}
		} else {
			response = nil
		}
	}
	if response != nil {
		m["response"] = response
		if saveErr := storage.Write(path, m); saveErr != nil {
			return nil, &Diagnostic{"publication_uncertain", path, errors.Join(e, saveErr)}
		}
	}
	if e != nil {
		if value.Obj(m["request"])["kind"] == "push" && nativeResponse != nil {
			// Settle an exact rejection from the original native result under
			// this dispatch lock. A missing or mixed status remains pending.
			return receipt(false)
		}
		return fail("publication_uncertain", "send", e)
	}
	m["response"] = response
	if e = storage.Write(path, m); e != nil {
		return nil, &Diagnostic{"publication_uncertain", path, e}
	}
	return receipt(false)
}

func nativePublication(kind any) bool {
	switch kind {
	case "push", "initial-push", "initial-draft", "partition-push", "partition-draft":
		return true
	}
	return false
}
