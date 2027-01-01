package ci

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Registry struct{ Path, Repository string }

func OpenRegistry(loc storage.Locations, dir, repository string) (Registry, error) {
	repo := strings.ToLower(strings.TrimPrefix(repository, "remote:"))
	root, err := loc.LegacyRoot(repo)
	if err != nil {
		return Registry{}, err
	}
	path := filepath.Join(root, "flaky-tests.json")
	if dir != "" {
		if err = storage.OutsideCheckout(path, dir); err != nil {
			return Registry{}, err
		}
	}
	return Registry{Path: path, Repository: repo}, nil
}

// The shared registry uses sorted ASCII JSON with default Python separators.
// Only structural separators get spaces, never punctuation in strings.
func registryDigest(v any) string {
	raw, err := value.Canonical(v)
	if err != nil {
		panic(err)
	}
	var out bytes.Buffer
	quoted, escape := false, false
	for _, b := range raw {
		out.WriteByte(b)
		switch {
		case escape:
			escape = false
		case b == '\\' && quoted:
			escape = true
		case b == '"':
			quoted = !quoted
		case !quoted && (b == ':' || b == ','):
			out.WriteByte(' ')
		}
	}
	return value.Hash(out.Bytes())
}

const registryLimit = 64 << 20

func (r Registry) Load() (value.Map, error) {
	data, _, err := storage.ReadRegular(r.Path, registryLimit)
	if errors.Is(err, os.ErrNotExist) {
		return value.Map{"observations": []any{}, "entries": value.Map{}, "scans": value.Map{}}, nil
	}
	if err != nil {
		return nil, err
	}
	m, err := value.Object(data)
	if err != nil || value.List(m["observations"]) == nil || value.Obj(m["entries"]) == nil || value.Obj(m["scans"]) == nil {
		return nil, errors.New("invalid flake registry")
	}
	for _, key := range []string{"issue_snapshots", "issue_failures"} {
		if raw, ok := m[key]; ok && value.Obj(raw) == nil {
			return nil, errors.New("invalid issue evidence")
		}
	}
	for key, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		link := value.String(entry["issue_url"])
		if _, err := issueNumber(r.Repository, link); err != nil || key != registryDigest([]any{identity(entry), link}) || value.List(entry["history"]) == nil {
			return nil, errors.New("damaged flake entry")
		}
	}
	for _, raw := range value.List(m["observations"]) {
		if !validObservation(r.Repository, value.Obj(raw)) {
			return nil, errors.New("damaged flake observation")
		}
	}
	return m, nil
}

func (r Registry) update(ctx context.Context, change func(value.Map) error) error {
	unlock, err := storage.Lock(ctx, r.Path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	data, err := r.Load()
	if err != nil {
		return err
	}
	if err = change(data); err != nil {
		return err
	}
	raw, err := value.Canonical(data)
	if err != nil {
		return err
	}
	if len(raw) >= registryLimit {
		return errors.New("flake registry exceeds storage limit")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return storage.Atomic(r.Path, append(raw, '\n'))
}

func validObservation(repo string, m value.Map) bool {
	if m["repo"] != repo || !fullSHA.MatchString(value.String(m["head"])) {
		return false
	}
	for _, key := range []string{"workflow", "job", "test", "url", "completed_at"} {
		if !value.Text(m[key]) {
			return false
		}
	}
	for _, key := range []string{"run_id", "attempt", "job_id"} {
		if value.Int(m[key]) <= 0 || !value.Equal(m[key], value.Int(m[key])) {
			return false
		}
	}
	return m["outcome"] != "fail" || value.Text(m["signature"])
}

func (r Registry) Save(ctx context.Context, observations []any) error {
	if len(observations) == 0 {
		return nil
	}
	return r.update(ctx, func(data value.Map) error {
		rows := value.List(data["observations"])
		seen := map[string]bool{}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			seen[value.MustDigest(row)] = true
		}
		for _, row := range observations {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !validObservation(r.Repository, value.Obj(row)) {
				return errors.New("incomplete or foreign test observation")
			}
			id := value.MustDigest(row)
			if !seen[id] {
				rows = append(rows, row)
				seen[id] = true
			}
		}
		data["observations"] = rows
		return nil
	})
}

func sortedEntries(data value.Map, selected map[string]bool) []any {
	entries := value.Obj(data["entries"])
	keys := []string{}
	for key, entry := range entries {
		if selected == nil || selected[value.MustDigest(identity(value.Obj(entry)))] {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	result := []any{}
	for _, key := range keys {
		result = append(result, entries[key])
	}
	return result
}
