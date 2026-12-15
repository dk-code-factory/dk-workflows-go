package gitstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// LockSourceEdits shares physical root and parent locks with every cooperating
// broker. Path reservations also cover not-yet-created parents; inode locks
// cover physical aliases. All locks are deduplicated and ordered globally before
// any comparison, creation or replacement. Callers must still revalidate routes.
func LockSourceEdits(ctx context.Context, state, directory string, endpoints []string) (func(), error) {
	locks, err := sourceEditLocks(state, directory, endpoints)
	if err != nil {
		return nil, err
	}
	releases := []func(){}
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, lock := range locks {
		unlock, err := storage.Lock(ctx, lock)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, unlock)
	}
	current, err := sourceEditLocks(state, directory, endpoints)
	if err != nil || !value.Equal(locks, current) {
		release()
		return nil, errors.Join(err, errors.New("source parent identities changed during lock admission"))
	}
	return release, nil
}

func sourceEditLocks(state, directory string, endpoints []string) ([]string, error) {
	state, err := storage.ResolveExisting(state)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	directories := map[string]bool{root: true}
	for _, endpoint := range endpoints {
		if !filepath.IsAbs(endpoint) {
			endpoint = filepath.Join(root, endpoint)
		}
		parent, err := storage.ResolveExisting(filepath.Dir(endpoint))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, parent)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("source edit parent escapes root")
		}
		for p := parent; ; p = filepath.Dir(p) {
			directories[p] = true
			if p == root {
				break
			}
		}
	}
	names := map[string]bool{}
	for dir := range directories {
		names[filepath.Join(state, "source-edit-locks", "path-"+value.Hash([]byte(dir))+".lock")] = true
		identity, err := storage.DirectoryIdentity(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		names[filepath.Join(state, "source-edit-locks", value.Hash([]byte(identity))+".lock")] = true
	}
	locks := make([]string, 0, len(names))
	for lock := range names {
		locks = append(locks, lock)
	}
	sort.Strings(locks)
	return locks, nil
}
