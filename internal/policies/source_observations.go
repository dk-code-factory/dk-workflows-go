package policies

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SourceObservations pins local facts consumed when the controller proposes an
// action. Intended Before/After effects may instead name remote Git blobs or
// describe future work. Neither side substitutes for these observed source facts.
type SourceObservations struct {
	Version int                 `json:"version"`
	Entries []SourceObservation `json:"entries"`
}

type SourceObservation struct {
	Path     string   `json:"path"`
	Physical string   `json:"physical"`
	Exists   bool     `json:"exists"`
	Hash     string   `json:"hash"`
	Mode     uint32   `json:"mode"`
	Kind     string   `json:"kind,omitempty"`
	Children []string `json:"children,omitempty"`
}

func validateSourceObservations(observed *SourceObservations) error {
	if observed == nil {
		return nil // legacy/unknown evidence remains distinguishable from empty
	}
	if observed.Version != 1 || observed.Entries == nil || len(observed.Entries) > 1024 {
		return errors.New("missing, partial or unsupported action source observations")
	}
	last := ""
	for _, entry := range observed.Entries {
		if preferences.RelativePath(entry.Path, false) != nil || preferences.RelativePath(entry.Physical, false) != nil || entry.Path <= last || entry.Mode&^0777 != 0 || entry.Exists && !digest.MatchString(entry.Hash) || !entry.Exists && (entry.Hash != "" || entry.Mode != 0) {
			return errors.New("damaged action source observation")
		}
		if entry.Kind != "" && entry.Kind != "directory" || entry.Kind == "directory" && (!entry.Exists || entry.Hash != sourceDirectoryHash(entry.Children)) || entry.Kind == "" && len(entry.Children) != 0 {
			return errors.New("damaged structural source observation")
		}
		childLast := ""
		for _, child := range entry.Children {
			if child <= childLast || child == "." || child == ".." || strings.ContainsAny(child, "/\\") {
				return errors.New("damaged source directory inventory")
			}
			childLast = child
		}
		last = entry.Path
	}
	return nil
}

func (r Resolver) observeActionSources(c Context) (*SourceObservations, error) {
	paths := c.Paths
	if c.Effects != nil {
		paths = []string{}
		for _, effect := range c.Effects {
			paths = append(paths, effect.Endpoints()...)
		}
	}
	if paths == nil {
		return nil, nil // unknown is not an explicit no-source plan
	}
	paths = canonicalStrings(paths)
	if len(paths) > 1024 {
		return nil, errors.New("action source observations require bounded subdivision")
	}
	observed := &SourceObservations{Version: 1, Entries: []SourceObservation{}}
	for _, path := range paths {
		if err := r.resourceCallContext().Err(); err != nil {
			return nil, err
		}
		physical, err := r.resolveResource(path)
		if err != nil {
			return nil, err
		}
		entry := SourceObservation{Path: path, Physical: physical}
		bytes, mode, err := storage.ReadRegular(filepath.Join(r.Directory, filepath.FromSlash(physical)), 64<<20)
		if errors.Is(err, os.ErrNotExist) || storage.IsNotDirectory(err) && r.topologyBlockedEndpoint(c.Effects, path, observed.Entries) {
			observed.Entries = append(observed.Entries, entry)
			continue
		}
		if err != nil && topologyEndpoint(c.Effects, path) {
			info, e := os.Lstat(filepath.Join(r.Directory, filepath.FromSlash(physical)))
			if e == nil && info.IsDir() && info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 {
				children, e := os.ReadDir(filepath.Join(r.Directory, filepath.FromSlash(physical)))
				if e != nil {
					return nil, e
				}
				if len(children) > 1024 {
					return nil, errors.New("source directory inventory exceeds bound")
				}
				entry.Kind = "directory"
				entry.Exists = true
				entry.Mode = uint32(info.Mode().Perm())
				entry.Children = []string{}
				for _, child := range children {
					entry.Children = append(entry.Children, child.Name())
				}
				entry.Hash = sourceDirectoryHash(entry.Children)
				observed.Entries = append(observed.Entries, entry)
				continue
			}
		}
		if err != nil {
			return nil, fmt.Errorf("observe current action source %s: %w", path, err)
		}
		entry.Exists, entry.Hash, entry.Mode = true, value.Hash(bytes), uint32(mode)
		observed.Entries = append(observed.Entries, entry)
	}
	return observed, validateSourceObservations(observed)
}

// Legacy apply effects name local preimages, so their current bytes/modes and
// target absence can be checked without inventing a historical observation.
// Other boundaries may describe future/remote effects; their producers own the
// fresh consumed evidence and conditional effect checks, not a Before/After guess.
func (r Resolver) checkLegacyApplySources(c Context) error {
	if r.Directory == "" || c.Boundary != "apply" || c.Effects == nil {
		return nil
	}
	observed, err := r.observeActionSources(c)
	if err != nil {
		return err
	}
	entries := map[string]SourceObservation{}
	for _, entry := range observed.Entries {
		entries[entry.Path] = entry
	}
	for _, effect := range c.Effects {
		path := effect.Path
		if effect.Kind == "rename" {
			path = effect.PreviousPath
			if entries[effect.Path].Exists {
				return errors.New("legacy rename target changed before action")
			}
		}
		entry, exists := entries[path]
		if !exists || entry.Exists != (effect.Before != "") || entry.Hash != effect.Before || entry.Mode != effect.BeforeMode {
			return errors.New("legacy apply preimage changed; current action requires renewed evidence")
		}
	}
	return nil
}

func (c Change) removedPath() string {
	switch c.Kind {
	case "delete":
		return c.Path
	case "rename":
		return c.PreviousPath
	}
	return ""
}

func topologyEndpoint(effects []Change, path string) bool {
	own, related := false, false
	for _, effect := range effects {
		for _, endpoint := range []string{effect.Path, effect.removedPath()} {
			if endpoint == "" {
				continue
			}
			if endpoint == path {
				own = true
			}
			if strings.HasPrefix(endpoint, path+"/") || strings.HasPrefix(path, endpoint+"/") {
				related = true
			}
		}
	}
	return own && related
}

// ENOTDIR is absence only beneath an exact observed regular-file deletion in
// this same action, and its current original bytes/mode are already retained
// as a separate source observation. Remote index/commit preimages do not stand
// in for this physical evidence. Arbitrary unobserved or aliased ancestors never
// become a known-empty source merely because another endpoint was proposed.
func (r Resolver) topologyBlockedEndpoint(effects []Change, path string, observed []SourceObservation) bool {
	for parent := filepath.ToSlash(filepath.Dir(path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
		raw, mode, err := storage.ReadRegular(filepath.Join(r.Directory, filepath.FromSlash(parent)), 64<<20)
		if err != nil {
			continue
		}
		physical, err := r.resolveResource(parent)
		if err != nil || physical != parent {
			return false
		}
		retained := false
		for _, entry := range observed {
			if entry.Path == parent && entry.Physical == parent && entry.Kind == "" && entry.Exists && entry.Hash == value.Hash(raw) && entry.Mode == uint32(mode) {
				retained = true
			}
		}
		if !retained {
			return false
		}
		for _, effect := range effects {
			if effect.removedPath() == parent {
				return true
			}
		}
		if r.actionTransition != nil && r.actionTransition.permitsBlockedDeletion(parent, path, value.Hash(raw), uint32(mode)) {
			return true
		}
		return false
	}
	return false
}

func sourceDirectoryHash(children []string) string {
	if len(children) == 0 {
		children = nil
	}
	return value.MustDigest(children)
}
