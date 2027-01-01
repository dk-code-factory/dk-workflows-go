package preferences

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Request receipts contain no catalog contents. The same request can recover
// only against the exact original or expected catalog under both write locks.
type receipt struct {
	path, binding string
	data          value.Map
}

func (s Store) CommitRequest(ctx context.Context, id string, proposal, review value.Map, check func() error) (value.Map, error) {
	if id == "" || check == nil || review == nil {
		return nil, errors.New("reviewed preference request required")
	}
	r := &receipt{path: filepath.Join(filepath.Dir(s.Path), "preference-requests", value.MustDigest(id)+".json"), binding: value.MustDigest([]any{id, proposal, review})}
	return s.commit(ctx, proposal, check, r)
}

func (r *receipt) recover(current string) (bool, error) {
	data, err := storage.Read(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	digest := data["digest"]
	delete(data, "digest")
	if digest != value.MustDigest(data) || !keys(data, []string{"version", "binding", "before", "after", "state"}) || !value.Equal(data["version"], 1) || data["binding"] != r.binding || !value.Text(data["before"]) || !value.Text(data["after"]) || data["state"] != "intent" && data["state"] != "verified" {
		return false, errors.New("damaged or mismatched preference request receipt")
	}
	r.data = data
	if current == data["after"] {
		return true, nil
	}
	if data["state"] == "intent" && current == data["before"] {
		return false, nil
	}
	return false, errors.New("preference catalog differs from retained request, inspect saved IDs")
}
func (r *receipt) save(state string) error {
	r.data["state"] = state
	return storage.Write(r.path, value.Merge(r.data, value.Map{"digest": value.MustDigest(r.data)}))
}
func (r *receipt) begin(before, after string) error {
	if r.data != nil {
		if r.data["after"] != after {
			return errors.New("projected preference result changed")
		}
		return nil
	}
	r.data = value.Map{"version": 1, "binding": r.binding, "before": before, "after": after}
	return r.save("intent")
}
