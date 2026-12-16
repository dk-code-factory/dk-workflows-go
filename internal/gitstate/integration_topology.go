package gitstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IntegrationDirectory retains the exact original directory being replaced.
// Its children must consist entirely of independently planned file deletions and
// their parents. An untracked, ignored, empty foreign or aliased child blocks it.
type IntegrationDirectory struct {
	Identity string
	Mode     uint32
	Entries  []string
}

func integrationPhysicalParent(path string) (string, error) {
	probe := path
	for {
		_, err := os.Lstat(probe)
		if err == nil {
			resolved, e := storage.ResolveExisting(probe)
			if e != nil || resolved != probe {
				return "", errors.Join(e, errors.New("integration parent aliases are restrictive"))
			}
			return path, nil
		}
		if !os.IsNotExist(err) && !storage.IsNotDirectory(err) {
			return "", err
		}
		next := filepath.Dir(probe)
		if next == probe {
			return "", err
		}
		probe = next
	}
}
func integrationParentIdentity(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) || storage.IsNotDirectory(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		identity, e := storage.DirectoryIdentity(path)
		if e != nil {
			return "", e
		}
		return "dir:" + value.MustDigest(value.Map{"identity": identity, "mode": uint32(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))}), nil
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("integration parent is neither directory nor planned regular file")
	}
	raw, mode, err := storage.ReadRegular(path, 8<<20)
	if err != nil {
		return "", err
	}
	identity, err := storage.RegularIdentity(info)
	if err != nil {
		return "", err
	}
	return "file:" + value.MustDigest(value.Map{"identity": identity, "hash": value.Hash(raw), "mode": uint32(mode)}), nil
}
func integrationDirectories(dir string, changes []IntegrationChange) (map[string]IntegrationDirectory, error) {
	removed := map[string]IntegrationChange{}
	for _, c := range changes {
		if c.BeforeHash != "" && c.AfterHash == "" {
			removed[c.Path] = c
		}
	}
	result := map[string]IntegrationDirectory{}
	for _, c := range changes {
		if c.AfterHash == "" {
			continue
		}
		root := filepath.Join(dir, filepath.FromSlash(c.Path))
		info, err := os.Lstat(root)
		if os.IsNotExist(err) || storage.IsNotDirectory(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, e := filepath.Rel(dir, path)
			if e != nil {
				return e
			}
			rel = filepath.ToSlash(rel)
			if !entry.IsDir() {
				change, ok := removed[rel]
				if !ok {
					return fmt.Errorf("integration directory contains foreign endpoint %s", rel)
				}
				raw, mode, e := storage.ReadRegular(path, 8<<20)
				if e != nil || value.Hash(raw) != change.BeforeHash || uint32(mode) != change.BeforeMode {
					return errors.Join(e, errors.New("integration topology file preimage differs"))
				}
				return nil
			}
			covered := false
			for p := range removed {
				if strings.HasPrefix(p, rel+"/") {
					covered = true
					break
				}
			}
			if !covered {
				return errors.New("integration directory contains an unrelated empty directory")
			}
			identity, e := storage.DirectoryIdentity(path)
			if e != nil {
				return e
			}
			stat, e := os.Lstat(path)
			if e != nil {
				return e
			}
			if stat.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
				return errors.New("integration directory has special permissions")
			}
			entries, e := os.ReadDir(path)
			if e != nil {
				return e
			}
			names := []string{}
			for _, child := range entries {
				names = append(names, child.Name())
			}
			result[rel] = IntegrationDirectory{identity, uint32(stat.Mode().Perm()), names}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}
func integrationEffectOrder(changes []IntegrationChange) []IntegrationChange {
	result := append([]IntegrationChange(nil), changes...)
	sort.SliceStable(result, func(i, j int) bool {
		di, dj := result[i].AfterHash == "", result[j].AfterHash == ""
		if di != dj {
			return di
		}
		if di {
			return result[i].Path > result[j].Path
		}
		return result[i].Path < result[j].Path
	})
	return result
}
func removeIntegrationDirectories(ctx context.Context, dir string, plan IntegrationPlan, parents map[string]string, gate IntegrationGate, observed func(string) error) error {
	paths := []string{}
	for path := range plan.Directories {
		paths = append(paths, path)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := gate(ctx, plan, "apply"); err != nil {
			return err
		}
		if err := verifyIntegrationParents(dir, parents); err != nil {
			return err
		}
		path := filepath.Join(dir, filepath.FromSlash(rel))
		expected := plan.Directories[rel]
		identity, err := storage.DirectoryIdentity(path)
		if err != nil || identity != expected.Identity {
			return errors.Join(err, errors.New("integration topology directory replaced"))
		}
		info, err := os.Lstat(path)
		if err != nil || uint32(info.Mode().Perm()) != expected.Mode {
			return errors.Join(err, errors.New("integration topology directory mode changed"))
		}
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 0 {
			return errors.Join(err, errors.New("integration topology directory is not empty"))
		}
		if err = storage.RemoveEmptyDirectory(path); err != nil {
			return err
		}
		parents[rel] = ""
		if err = observed("after-directory:" + rel); err != nil {
			return err
		}
	}
	return nil
}
