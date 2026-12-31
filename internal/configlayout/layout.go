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

const Revision = 1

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

func acquire(ctx context.Context, loc storage.Locations, write bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "configuration-history")
	path := dir + ".lock"
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Older Go admissions predate the shared lock. Only those directories
		// may be read without it. Never recreate a missing upstream lock.
		entries, readErr := os.ReadDir(dir)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, readErr
		}
		for _, entry := range entries {
			if !entry.IsDir() || (entry.Name() != "admissions" && !legacyDirectory.MatchString(entry.Name())) {
				return nil, errors.New("configuration history lock missing; restore private history")
			}
		}
		if !write {
			return func() {}, nil
		}
	} else if err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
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
	if err = inspect(dir); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func inspect(dir string) error {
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
		if revision, ok := row["layout_revision"]; ok && revision != json.Number(strconv.Itoa(Revision)) {
			return fmt.Errorf("unsupported configuration layout in %s", id)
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
	if owner != "" {
		return fmt.Errorf("configuration upgrade pending; reconcile original request %s", owner)
	}
	return nil
}
