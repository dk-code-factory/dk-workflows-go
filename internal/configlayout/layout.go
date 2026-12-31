// Package configlayout coordinates Go settings consumers with upstream's
// configuration-history lock. Layout revisions are independent of releases.
package configlayout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Baseline = 1
const Revision = Baseline

var requestName = regexp.MustCompile(`^cfg-[0-9a-f]{32}\.json$`)
var legacyDirectory = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Read holds a shared lock across the complete resolution. Never create
// history on inspection or wait indefinitely for an upstream writer.
func Read(loc storage.Locations) (func(), error) {
	return acquire(context.Background(), loc, false)
}

// Write takes the history lock before any domain lock, as upstream does.
func Write(ctx context.Context, loc storage.Locations) (func(), error) {
	return acquire(ctx, loc, true)
}

// History exposes validated requests only within a locked upgrade transaction.
// Ordinary settings access always fails closed while an owner is active.
type History struct {
	Directory string
	Records   map[string]value.Map
	Active    string
}

func Upgrade(ctx context.Context, loc storage.Locations, target int, write bool, fn func(History) error) error {
	if target < Baseline {
		return errors.New("invalid upgrade target")
	}
	var h History
	release, err := lockHistory(ctx, loc, write, target, &h)
	if err != nil {
		return err
	}
	defer release()
	return fn(h)
}

func acquire(ctx context.Context, loc storage.Locations, write bool) (func(), error) {
	return lockHistory(ctx, loc, write, Revision, nil)
}

func lockHistory(ctx context.Context, loc storage.Locations, write bool, target int, history *History) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "configuration-history")
	if history != nil {
		history.Directory = dir
		history.Records = map[string]value.Map{}
	}
	path := dir + ".lock"
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Older Go admissions predate the shared lock. Only those directories
		// may be read without it. Never recreate a missing upstream lock.
		entries, readErr := os.ReadDir(dir)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, readErr
		}
		// The first writer can create the lock and history between Lstat
		// and ReadDir. In that case join the lock instead of reporting damage.
		info, err = os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			for _, entry := range entries {
				if !entry.IsDir() || (entry.Name() != "admissions" && !legacyDirectory.MatchString(entry.Name())) {
					return nil, errors.New("configuration history lock missing; restore private history")
				}
			}
			if !write {
				return func() {}, nil
			}
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}
	if info != nil && !info.Mode().IsRegular() {
		return nil, errors.New("invalid configuration history lock")
	}
	var unlock func()
	if write {
		unlock, err = storage.Lock(ctx, path)
		if err != nil {
			return nil, err
		}
	} else {
		unlock, err = storage.TryReadLockExisting(path)
		if err != nil {
			return nil, fmt.Errorf("configuration history unavailable: %w", err)
		}
	}
	if err = inspect(dir, target, history); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func inspect(dir string, target int, history *History) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owner := ""
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "cfg-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if !requestName.MatchString(name) || !entry.Type().IsRegular() {
			return fmt.Errorf("invalid configuration request %q", name)
		}
		row, err := storage.Read(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(name, ".json")
		if row["id"] != id || value.Obj(row["context"]) == nil {
			return fmt.Errorf("damaged configuration request %s", id)
		}
		if raw, ok := row["layout_revision"]; ok {
			n, valid := raw.(json.Number)
			revision, parseErr := strconv.Atoi(string(n))
			if !valid || parseErr != nil || revision < Baseline || revision > target {
				return fmt.Errorf("unsupported configuration layout in %s", id)
			}
		}
		if history != nil {
			history.Records[id] = row
		}
		switch row["status"] {
		case "applied", "cancelled":
			continue
		case "open", "prepared", "clarification", "applying":
		default:
			return fmt.Errorf("invalid configuration request status in %s", id)
		}
		if _, upgrade := row["upgrade"]; upgrade {
			if owner != "" {
				return errors.New("conflicting configuration upgrade owners; restore private history")
			}
			owner = id
		}
	}
	if history != nil {
		history.Active = owner
		return nil
	}
	if owner != "" {
		return fmt.Errorf("configuration upgrade pending; reconcile original request %s", owner)
	}
	return nil
}
