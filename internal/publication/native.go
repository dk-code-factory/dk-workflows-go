package publication

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const nativeResultBytes = 4 << 20

// RetainNativeResult closes the native-result / journal-receipt gap. It is a
// single immutable original under the existing operation directory, not another
// workflow store. The original request/intent owns its dispatch and authority.
func (j Journal) RetainNativeResult(path string, operation value.Map, result any) error {
	path, err := j.owned(path)
	if err != nil {
		return err
	}
	if operation["status"] != "pending" || operation["intent"] == nil || result == nil {
		return errors.New("original pending intent and native result required")
	}
	envelope := value.Map{"version": 1, "operation_id": operation["operation_id"], "request_hash": operation["request_hash"], "result": result, "digest": value.MustDigest(result)}
	nativePath, err := j.owned(path + ".native")
	if err != nil {
		return err
	}
	existing, err := storage.Read(nativePath)
	if err == nil {
		if !value.Equal(existing, envelope) {
			return errors.New("original native publication result changed")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := value.Canonical(envelope)
	if err != nil || len(raw) > nativeResultBytes {
		return errors.New("native publication result exceeds bound")
	}
	return storage.Write(nativePath, envelope)
}

func (j Journal) nativeResult(path string, operation value.Map) (any, error) {
	nativePath, err := j.owned(path + ".native")
	if err != nil {
		return nil, err
	}
	m, err := storage.Read(nativePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if raw, err := value.Canonical(m); err != nil || len(raw) > nativeResultBytes {
		return nil, errors.New("native publication result exceeds bound")
	}
	if len(m) != 5 || !value.Equal(m["version"], 1) || m["operation_id"] != operation["operation_id"] || m["request_hash"] != operation["request_hash"] || m["result"] == nil || m["digest"] != value.MustDigest(m["result"]) {
		return nil, errors.New("native publication result proof missing or changed")
	}
	return m["result"], nil
}

// NativeCall is implemented by native adapters that durably retain actual raw
// command evidence before returning to the controller. Response loss before any
// attributable result remains uncertain; discovery of a matching PR is no proof.
type NativeCall interface {
	CallRecorded(context.Context, string, string, value.Map, func(value.Map) error) (any, error)
}

// Response reads an original result without dispatching or accepting its effect.
func (j Journal) Response(path string) (any, error) {
	m, err := j.Load(path)
	if err != nil {
		return nil, err
	}
	native, err := j.nativeResult(path, m)
	if err != nil {
		return nil, err
	}
	if native != nil {
		if m["response"] != nil && !value.Equal(nativeReference(native), m["response"]) {
			return nil, errors.New("native result differs from retained response")
		}
		return native, nil
	}
	if m["response"] != nil {
		return nil, errors.New("initial original native result proof missing")
	}
	return nil, nil
}

// RetireUnsentInitialDraft preserves a preparation whose exact intended head
// changed through controller-owned integration. Only a provably undispatched
// preparation can retire; pending/native effects never enter this path.
func (j Journal) RetireUnsentInitialDraft(ctx context.Context, path string) error {
	path, err := j.owned(path)
	if err != nil {
		return err
	}
	dispatch, err := storage.Lock(ctx, filepath.Join(filepath.Dir(filepath.Dir(path)), ".dispatch.lock"))
	if err != nil {
		return err
	}
	defer dispatch()
	unlock, err := storage.Lock(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	m, err := j.Load(path)
	if err != nil {
		return err
	}
	if m["status"] != "prepared" || value.Obj(m["request"])["kind"] != "initial-draft" || m["intent"] != nil || m["response"] != nil {
		return errors.New("only original undispatched initial draft can retire")
	}
	native, err := j.nativeResult(path, m)
	if err != nil || native != nil {
		return errors.Join(err, errors.New("native evidence prohibits retiring preparation"))
	}
	return retireUnsent(path, m)
}

// The caller holds the dispatch lock and has checked for any prior effect.
func retireUnsent(path string, m value.Map) error {
	m["status"] = "not_applied"
	m["unsent_retirement"] = value.Map{"version": 1, "request_hash": m["request_hash"], "reason": "intended head/base superseded before dispatch"}
	return storage.Write(path, m)
}

func nativeReference(result any) value.Map {
	return value.Map{"native_result_version": 1, "digest": value.MustDigest(result)}
}
