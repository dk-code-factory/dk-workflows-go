package policies

import (
	"errors"
	"os"
	"path/filepath"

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
	Path     string `json:"path"`
	Physical string `json:"physical"`
	Exists   bool   `json:"exists"`
	Hash     string `json:"hash"`
	Mode     uint32 `json:"mode"`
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
		if errors.Is(err, os.ErrNotExist) {
			observed.Entries = append(observed.Entries, entry)
			continue
		}
		if err != nil {
			return nil, err
		}
		entry.Exists, entry.Hash, entry.Mode = true, value.Hash(bytes), uint32(mode)
		observed.Entries = append(observed.Entries, entry)
	}
	return observed, validateSourceObservations(observed)
}
