package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var feedbackSourceDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Metadata/reply publication changes the PR proof consumed by its existing
// stable maintenance assignment. Refresh that evidence under the owning fix's
// original allowances; a new PR proof cannot change semantic/execution controls.
func (w *DecisionInvestigator) refreshFixMaintenance(ctx context.Context, managed *ManagedWorker, request Request) (context.Context, error) {
	control, _ := ctx.Value(fixLifecycleKey{}).(*tasks.Workflow)
	if control == nil {
		return ctx, errors.New("decision maintenance refresh lacks owning fix control")
	}
	fresh, _, err := managed.capture(ctx, request)
	if err != nil {
		return ctx, err
	}
	manifest, err := managed.Store.Read()
	if err != nil {
		return ctx, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[fresh.Key])
	if entry["result"] == nil || entry["claim"] != nil || entry["invalidated"] != nil {
		return ctx, nil
	}
	saved, err := managed.Store.Saved(entry)
	if err != nil {
		return ctx, err
	}
	if saved["fingerprint"] == fresh.Fingerprint || saved["status"] != "complete" {
		return ctx, nil
	}
	read := func(components value.Map) (value.Map, error) {
		resource := value.Obj(value.Obj(components["inputs"])["investigation"])
		hash := value.String(resource["sha256"])
		if resource["kind"] != "file" || !feedbackSourceDigest.MatchString(hash) {
			return nil, errors.New("original maintenance capture unavailable")
		}
		path := filepath.Join(managed.Store.Root, "inputs", hash+".json")
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || filepath.Dir(resolved) != filepath.Join(managed.Store.Root, "inputs") {
			return nil, errors.New("original maintenance input escapes store")
		}
		data, err := os.ReadFile(resolved)
		if err != nil || value.Hash(data) != hash {
			return nil, errors.New("original maintenance input changed")
		}
		return value.Object(data)
	}
	original, err := read(value.Obj(entry["components"]))
	if err != nil {
		return ctx, err
	}
	current, err := read(fresh.Components)
	if err != nil {
		return ctx, err
	}
	oldInput, nextInput := value.Merge(value.Obj(original["input"]), value.Map{}), value.Merge(value.Obj(current["input"]), value.Map{})
	oldSource, nextSource := oldInput["source"], nextInput["source"]
	delete(oldInput, "source")
	delete(nextInput, "source")
	original["input"], current["input"] = oldInput, nextInput
	if oldSource == nil || nextSource == nil || value.Equal(oldSource, nextSource) || !value.Equal(original, current) {
		return ctx, errors.New("maintenance semantic/policy/runtime controls changed; preserve original assignment")
	}
	// The original capture selects raw or structured SDK output. Legacy
	// investigation references do not carry that output contract themselves.
	if err = managed.Store.ValidateOriginal(fresh.Key, value.Obj(entry["result"])); err != nil {
		return ctx, err
	}
	authority := tasks.Continued(ctx)
	authority.Retry = true
	ctx = tasks.WithContinuation(ctx, authority)
	cycle, err := control.RefreshCycle(ctx, "")
	if err != nil {
		return ctx, err
	}
	err = managed.Store.ValidateRefresh(fresh, cycle)
	if errors.Is(err, tasks.ErrRefreshCycle) {
		cycle, err = control.RefreshCycle(ctx, cycle)
		if err == nil {
			err = managed.Store.ValidateRefresh(fresh, cycle)
		}
	}
	if err != nil {
		return ctx, err
	}
	authority = tasks.Continued(ctx)
	authority.Retry, authority.RefreshCycle = true, cycle
	return tasks.WithContinuation(ctx, authority), nil
}
