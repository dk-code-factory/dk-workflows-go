package preferences

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SaveHandoff leaves the last complete task input intact while new
// applicability decisions are pending. The output is also the only source
// of earlier decisions for a file-backed request.
func (s Store) SaveHandoff(ctx context.Context, checkout, output string, input value.Map) (value.Map, error) {
	if !keys(input, []string{"mode", "paths", "condition_context"}, "decisions") || value.List(input["paths"]) == nil || !value.Text(output) {
		return nil, errors.New("handoff requires mode, paths, condition_context and a private output")
	}
	if raw, ok := input["decisions"]; ok && value.List(raw) == nil {
		return nil, errors.New("handoff decisions must be an array")
	}
	if err := storage.OutsideCheckout(output, checkout); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(output); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("handoff must be a regular file")
	}
	parent, err := storage.PrivateRoot(filepath.Dir(output), "")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(parent, filepath.Base(output))
	if path == s.Path {
		return nil, errors.New("cannot replace preference catalog")
	}
	lock := filepath.Join(filepath.Dir(path), ".preference-"+value.MustDigest(path)+".lock")
	if info, err := os.Lstat(lock); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("invalid handoff lock")
	}
	release, err := storage.Lock(ctx, lock)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var previous value.Map
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("existing handoff must be a private regular file")
		}
		previous, err = storage.Read(path)
		if err != nil {
			return nil, err
		}
		if !keys(previous, []string{"selection", "condition_context", "decisions"}) || value.List(previous["decisions"]) == nil || value.List(value.Obj(previous["selection"])["records"]) == nil {
			return nil, errors.New("invalid prior preference handoff")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	built, err := s.Handoff(value.String(input["mode"]), value.List(input["paths"]), input["condition_context"], previous, value.List(input["decisions"]))
	if err != nil {
		return nil, err
	}
	result := value.Map{"complete": built["complete"], "pending": built["pending"], "unchanged": false, "path": nil}
	if built["complete"] != true {
		return result, nil
	}
	result["path"] = path
	if value.Equal(previous, built["handoff"]) {
		result["unchanged"] = true
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := storage.Write(path, built["handoff"]); err != nil {
		return nil, err
	}
	return result, nil
}
