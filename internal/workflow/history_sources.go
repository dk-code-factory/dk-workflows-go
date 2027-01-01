package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func historySourcePath(cache, digest, suffix string) (string, error) {
	if !validHistoryDigest(digest) {
		return "", errors.New("invalid history source digest")
	}
	root := filepath.Join(cache, "sources")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("private history source directory required")
	}
	return filepath.Join(root, digest+suffix), nil
}

func (s *historyScan) saveSource(item value.Map, key, suffix string, data []byte) error {
	digest := value.Hash(data)
	path, err := historySourcePath(s.cache, digest, suffix)
	if err != nil {
		return err
	}
	if err = storage.Atomic(path, data); err != nil {
		return err
	}
	item[key+"_file"], item[key+"_digest"] = path, digest
	return nil
}

// Paths are always derived from validated digests, including after relocation.
func (s *historyScan) verifySources(item value.Map, source, archive string) bool {
	for _, ref := range []struct {
		key, digest, suffix string
		limit               int64
	}{
		{"source", source, ".json", maxHistoryCacheBytes},
		{"archive", archive, ".zip", 1 << 20},
	} {
		path, err := historySourcePath(s.cache, ref.digest, ref.suffix)
		if err != nil {
			return false
		}
		raw, mode, err := storage.ReadRegular(path, ref.limit)
		if err != nil || mode&0077 != 0 || value.Hash(raw) != ref.digest {
			return false
		}
		item[ref.key+"_file"], item[ref.key+"_digest"] = path, ref.digest
	}
	return true
}

func (s *historyScan) interrupted(cause error) error {
	if len(s.sources) == 0 {
		return cause
	}
	report := value.Map{"repository": s.collector.repository, "attempt_sources": s.sources, "runs_file": s.listingFile, "observations": s.observations, "missing": s.missing, "limited": true, "authority": false}
	path := filepath.Join(filepath.Dir(s.cache), value.MustDigest(report)+".json")
	if err := storage.Write(path, report); err != nil {
		return errors.Join(cause, err)
	}
	return fmt.Errorf("historical scan interrupted, private evidence at %s: %w", path, cause)
}
