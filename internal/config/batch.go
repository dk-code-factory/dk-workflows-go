package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DomainBatch retains exact reviewed operations and raw revisions, never
// caller-selected destinations. Scope in the parent admission is the checkout.
type DomainBatch struct {
	Guidance   string            `json:"guidance,omitempty"`
	PR         string            `json:"pr,omitempty"`
	Reads      []string          `json:"reads,omitempty"`
	Upstream   string            `json:"upstream,omitempty"`
	Operations []value.Map       `json:"operations"`
	Inputs     map[string]string `json:"inputs"`
	Results    []string          `json:"results"`
}

type domainStep struct {
	domain, scope, path string
	op                  value.Map
	next                []byte
}

func (l Loader) batchPaths(repository string, b *DomainBatch, migrating bool) ([]domainStep, []string, error) {

	var steps []domainStep
	var paths []string
	targets := map[string]bool{}
	if b.PR != "" {
		base, _, err := partitionIdentity(b.PR)
		if err != nil || base != sourceIdentity(repository) && (!migrating || base != sourceIdentity(b.Upstream)) {
			return nil, nil, errors.New("batch PR repository mismatch")
		}
	}
	for _, op := range b.Operations {
		domain := value.String(op["domain"])
		scope := ""
		if domain == "preferences" && !migrating {
			return nil, nil, errors.New("use the explicit preference commit command outside an upgrade")
		}
		if (domain == "preferences") != (op["scope"] == "catalog") {
			return nil, nil, errors.New("preference operation requires catalog scope")
		}
		if (domain == "pr-partition") != (op["scope"] == "pr") {
			return nil, nil, errors.New("partition operation needs PR scope")
		}
		switch op["scope"] {
		case "pr":
			scope = b.PR
		case "user":
		case "repo", "catalog":
			if repository == "" {
				return nil, nil, errors.New("missing repository scope")
			}
			scope = domainOwner(domain, repository, b.PR)
		default:
			return nil, nil, errors.New("configuration operations require explicit user or repo scope")
		}
		path, err := l.domainPath(domain, scope)
		if err != nil {
			return nil, nil, err
		}
		if targets[path] {
			return nil, nil, errors.New("combine operations on the same configuration store")
		}
		targets[path] = true
		steps = append(steps, domainStep{domain: domain, scope: scope, path: path, op: op})
	}
	names := append([]string{"workflow"}, b.Reads...)
	for _, step := range steps {
		names = append(names, step.domain)
	}
	for _, name := range names {
		owners := domainOwners(name, domainOwner(name, repository, b.PR), b.Upstream)
		if name == "pr-partition" {
			owners = []string{b.PR}
		}
		for _, owner := range owners {
			p, err := l.domainPath(name, owner)
			if err != nil {
				return nil, nil, err
			}
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return steps, slices.Compact(paths), nil
}

func (l Loader) PrepareBatch(id, ask, repository, upstream string, operations []any, reads ...string) (Admission, error) {
	return l.PrepareBatchForPR(id, ask, repository, upstream, "", operations, reads...)
}
func (l Loader) PrepareBatchForPR(id, ask, repository, upstream, pr string, operations []any, reads ...string) (Admission, error) {
	domains := slices.Clone(reads)
	for _, item := range operations {
		domains = append(domains, value.String(value.Obj(item)["domain"]))
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, pr, domains...)...)
	if err != nil {
		return Admission{}, err
	}
	defer release()
	return l.prepareBatchLocked(id, ask, repository, upstream, pr, operations, reads, false)
}

func (l Loader) prepareBatchLocked(id, ask, repository, upstream, pr string, operations []any, reads []string, migrating bool) (Admission, error) {
	if len(operations) == 0 && !migrating {
		return Admission{}, errors.New("no configuration operations")
	}
	if !value.Text(ask) {
		return Admission{}, errors.New("missing original configuration request")
	}
	b := &DomainBatch{PR: pr, Operations: []value.Map{}, Results: []string{}, Reads: slices.Clone(reads), Upstream: upstream, Inputs: map[string]string{}}
	for _, op := range operations {
		b.Operations = append(b.Operations, value.Obj(value.Clone(op)))
	}
	steps, paths, err := l.batchPaths(repository, b, migrating)
	if err != nil {
		return Admission{}, err
	}
	raw := map[string][]byte{}
	for _, p := range paths {
		data, err := domainBytes(p)
		if err != nil {
			return Admission{}, err
		}
		raw[p] = data
		b.Inputs[value.MustDigest(p)] = domainRevision(data)
	}
	for _, step := range steps {
		next, err := projectSettings(step.op, step.scope, raw[step.path], migrating)
		if err != nil {
			return Admission{}, err
		}
		if step.domain == "workflow" && step.op["action"] == "set" {
			old, err := projectionInput(step.domain, step.scope, raw[step.path], migrating)
			if err != nil {
				return Admission{}, err
			}
			step.op["changes"] = workflowChanges(value.Obj(old), value.Obj(step.op["value"]), nil)
			delete(step.op, "value")
		}
		if step.domain == "preferences" {
			delete(value.Obj(step.op["proposal"]), "context")
		}
		b.Results = append(b.Results, domainRevision(next))
	}
	path, err := l.ScopePath(repository)
	if err != nil {
		return Admission{}, err
	}
	settings, err := projectionInput("workflow", repository, raw[path], migrating)
	if err != nil {
		return Admission{}, err
	}
	if settings == nil {
		settings = value.Map{}
	}
	return Admission{ID: "cfg-" + value.MustDigest([]string{id, ask, repository, "domains"})[:32], Request: ask, Source: "user:workflow", Quote: ask, Scope: repository, Domain: "settings", Patch: value.Map{}, Batch: b, Expected: value.MustDigest(settings)}, nil
}

// Pending markers reserve the affected stores between process lifetimes.
// The caller holds the shared configuration-history writer lock.
func (l Loader) checkPending(paths []string, own string) (string, error) {
	root, err := l.Locations.Path("tasks")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "configuration-history", "admissions", "pending")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		marker, err := storage.Read(filepath.Join(dir, entry.Name()))
		if err != nil {
			return "", err
		}
		digest := marker["digest"]
		delete(marker, "digest")
		if digest != value.MustDigest(marker) || len(value.List(marker["paths"])) == 0 || !value.Text(marker["binding"]) || entry.Name() != value.String(marker["binding"])+".json" {
			return "", errors.New("damaged pending configuration marker")
		}
		if marker["binding"] == own {
			if !value.Equal(paths, marker["paths"]) {
				return "", errors.New("pending configuration addresses changed")
			}
			continue
		}
		for _, p := range value.List(marker["paths"]) {
			if slices.Contains(paths, value.String(p)) {
				return "", fmt.Errorf("reconcile interrupted configuration request %s first", marker["id"])
			}
		}
	}
	return filepath.Join(dir, own+".json"), nil
}

func writeDomain(path string, next []byte) error {
	if next == nil {
		return storage.RemoveFile(path)
	}
	return storage.Atomic(path, next)
}

func (l Loader) admitBatch(ctx context.Context, a Admission, history string, revisions value.Map, replace func(string, []byte) error) (value.Map, error) {
	return l.applyBatch(ctx, a, history, revisions, replace, nil)
}

// Only a reserved upgrade supplies a checkpoint hook. Ordinary admissions
// always validate the original workflow against the installed schema.
func (l Loader) applyBatch(ctx context.Context, a Admission, history string, revisions value.Map, replace func(string, []byte) error, checkpoint func(value.Map) error) (value.Map, error) {
	migrating := checkpoint != nil
	if !migrating && len(a.Batch.Operations) == 0 {
		return nil, errors.New("no configuration operations")
	}
	b := a.Batch
	if a.Domain != "settings" || len(a.Patch) != 0 || a.Reset != nil || len(b.Results) != len(b.Operations) {
		return nil, errors.New("invalid configuration batch envelope")
	}
	steps, paths, err := l.batchPaths(a.Scope, b, migrating)
	if err != nil {
		return nil, err
	}
	if len(paths) != len(b.Inputs) {
		return nil, errors.New("missing governing configuration inputs")
	}
	request := value.Clone(a)
	binding := value.MustDigest(request)
	marker, err := l.checkPending(paths, binding)
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		lock := strings.TrimSuffix(p, filepath.Ext(p)) + ".lock"
		if filepath.Base(p) == "ci-exceptions.json" || partitionFile.MatchString(filepath.Base(p)) {
			lock = p + ".lock"
		}
		unlock, err := storage.Lock(ctx, lock)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	journal, err := storage.Read(history)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		if err = l.verifyReview(a); err != nil {
			return nil, err
		}
		journal = value.Map{"version": 1, "request": request, "binding": binding, "completed": 0, "intent": false}
	} else if err != nil {
		return nil, err
	} else {
		digest := journal["digest"]
		delete(journal, "digest")
		if digest != value.MustDigest(journal) || !value.Equal(journal["version"], 1) || journal["binding"] != binding || !value.Equal(journal["request"], request) || len(value.List(journal["preimages"])) != len(steps) {
			return nil, errors.New("configuration batch changed or journal damaged")
		}
	}
	active, ok := journal["intent"].(bool)
	if !ok {
		return nil, errors.New("missing batch write intent")
	}
	completed := value.Int(journal["completed"])
	if completed < 0 || completed > len(steps) || !value.Equal(journal["completed"], completed) {
		return nil, errors.New("invalid configuration batch progress")
	}
	// A durable journal authorizes only its next replacement. A matching
	// after-image for any later operation is still an unreviewed external edit.
	expected := map[string]string{}
	for _, p := range paths {
		expected[p] = b.Inputs[value.MustDigest(p)]
	}
	for i, step := range steps[:completed] {
		expected[step.path] = b.Results[i]
	}
	raw := map[string][]byte{}
	for _, p := range paths {
		data, err := domainBytes(p)
		if err != nil {
			return nil, err
		}
		uncertain := active && completed < len(steps) && p == steps[completed].path && domainRevision(data) == b.Results[completed]
		if domainRevision(data) != expected[p] && !uncertain {
			return nil, errors.New("configuration changed before batch application or recovery")
		}
		raw[p] = data
	}
	if fresh {
		for _, scope := range []string{"", a.Scope, b.Upstream} {
			path, err := l.ScopePath(scope)
			if err != nil {
				return nil, err
			}
			settings, err := projectionInput("workflow", scope, raw[path], migrating)
			if err != nil {
				return nil, err
			}
			if settings == nil {
				settings = value.Map{}
			}
			digest := value.MustDigest(settings)
			if scope == a.Scope && digest != a.Expected || revisions != nil && revisions[scope] != digest {
				return nil, errors.New("configuration batch expected revision changed")
			}
		}
	}
	before := []any{}
	for i, step := range steps {
		current := raw[step.path]
		old, err := projectionInput(step.domain, step.scope, current, migrating)
		if err != nil {
			return nil, err
		}
		if fresh {
			if step.domain == "preferences" {
				changes, err := preferenceChanges(step.op, step.scope, old)
				if err != nil {
					return nil, err
				}
				before = append(before, value.Map{"changes": changes})
			} else if skillDomainEdit(step.domain) {
				changes, err := skillChanges(step.op, value.Obj(old))
				if err != nil {
					return nil, err
				}
				before = append(before, value.Map{"changes": changes})
			} else if step.domain == "workflow" && step.op["action"] == "set" {
				// The retained changes already include all affected preimages.
				before = append(before, value.Map{"present": current != nil})
			} else {
				before = append(before, value.Map{"present": current != nil, "value": old})
			}
		}
		if i < completed || active && i == completed && domainRevision(current) == b.Results[i] {
			continue
		}
		op := step.op
		if step.domain == "workflow" && op["action"] == "set" {
			op, err = expandWorkflow(op, current)
			if err != nil {
				return nil, err
			}
		}
		next, err := projectSettings(op, step.scope, current, migrating)
		if err != nil {
			return nil, err
		}
		if domainRevision(next) != b.Results[i] {
			return nil, errors.New("configuration projection changed")
		}
		steps[i].next = next
	}
	save := func() error {
		delete(journal, "digest")
		journal["digest"] = value.MustDigest(journal)
		if err := storage.Write(history, journal); err != nil {
			return err
		}
		if checkpoint != nil {
			return checkpoint(journal)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fresh {
		reservation := value.Map{"id": a.ID, "binding": binding, "paths": paths}
		reservation["digest"] = value.MustDigest(reservation)
		if err = storage.Write(marker, reservation); err != nil {
			return nil, err
		}
		journal["preimages"] = before
		if err = save(); err != nil {
			return nil, err
		}
	} else if completed < len(steps) {
		if _, err = os.Stat(marker); err != nil {
			return nil, errors.New("missing pending configuration marker")
		}
	}
	if !fresh && checkpoint != nil {
		if err = checkpoint(journal); err != nil {
			return nil, err
		}
	}
	for i := completed; i < len(steps); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		step := steps[i]
		for _, p := range paths {
			current, err := domainBytes(p)
			if err != nil || domainRevision(current) != domainRevision(raw[p]) {
				return nil, errors.New("configuration changed during application")
			}
		}
		current := raw[step.path]
		if domainRevision(current) != b.Results[i] {
			if journal["intent"] != true {
				journal["intent"] = true
				if err = save(); err != nil {
					return nil, err
				}
			}
			if err = ctx.Err(); err != nil {
				return nil, err
			}
			if err = replace(step.path, step.next); err != nil {
				return nil, err
			}
		}
		observed, err := domainBytes(step.path)
		if err != nil || domainRevision(observed) != b.Results[i] {
			return nil, errors.New("configuration batch readback failed")
		}
		raw[step.path] = observed
		journal["intent"] = false
		journal["completed"] = i + 1
		if err = save(); err != nil {
			return nil, err
		}
	}
	if err = storage.RemoveFile(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return value.Map{"id": a.ID, "history": history, "completed": len(steps), "binding": binding, "results": b.Results}, nil
}

// CheckAdmissionContext prevents an admission from using an inherited repository
// as its local target or resolving private state inside the working tree.
func (l Loader) CheckAdmissionContext(a Admission, repository, upstream, checkout string) error {
	return l.CheckAdmissionForPR(a, repository, upstream, checkout, "")
}
func (l Loader) CheckAdmissionForPR(a Admission, repository, upstream, checkout, pr string) error {
	return l.checkBatchContext(a, repository, upstream, checkout, pr, false)
}
func (l Loader) checkBatchContext(a Admission, repository, upstream, checkout, pr string, migrating bool) error {
	if a.Batch != nil && a.Batch.PR != "" && a.Batch.PR != pr {
		return errors.New("configuration PR changed")
	}
	if a.Review != nil && (a.Review.Repository != repository || a.Review.Upstream != upstream) {
		return errors.New("configuration assessment context changed")
	}
	if a.Batch == nil {
		return nil
	}
	if a.Scope != repository || a.Batch.Upstream != upstream {
		return errors.New("batch repository context changed")
	}
	_, paths, err := l.batchPaths(repository, a.Batch, migrating)
	if err != nil {
		return err
	}
	if !migrating {
		digest, err := a.Batch.instructionFingerprint(context.Background(), repository, checkout)
		if err != nil {
			return err
		}
		if digest != a.Batch.Guidance {
			return errors.New("selected repository guidance changed since proposal")
		}
	}
	if checkout != "" {
		for _, p := range paths {
			if err = storage.Outside(p, checkout); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *DomainBatch) receiptScopes(repository string) []string {
	if b == nil {
		return configlayout.Scopes(repository, "")
	}
	domains := slices.Clone(b.Reads)
	for _, op := range b.Operations {
		domains = append(domains, value.String(op["domain"]))
	}
	return configlayout.Scopes(repository, b.PR, domains...)
}
