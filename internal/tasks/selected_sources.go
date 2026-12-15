package tasks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SelectedSources keeps logical broker paths separate from their physical
// checkout destinations. Missing selections admit no readable files.
type SelectedSources struct {
	Resources value.Map
	Routes    value.Map
	Files     []string
	Missing   []string
}

type selectedSources struct {
	ctx       context.Context
	root      string
	capturer  *ResourceCapturer
	allowed   map[string]bool
	capture   bool
	selection SelectedSources
}

// CaptureSelectedSources hashes logical selections with the existing file
// resource format. Non-nil Git names restrict physical files to independently
// enumerated regular sources; ignored targets are never read into snapshots.
func CaptureSelectedSources(ctx context.Context, directory string, paths, gitNames []string) (SelectedSources, error) {
	return selectedSourcePaths(ctx, directory, paths, gitNames, true)
}

// SelectSourcePaths observes logical names and routes without reading file bytes.
func SelectSourcePaths(ctx context.Context, directory string, paths []string) (SelectedSources, error) {
	return selectedSourcePaths(ctx, directory, paths, nil, false)
}

func selectedSourcePaths(ctx context.Context, directory string, paths, gitNames []string, capture bool) (SelectedSources, error) {
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return SelectedSources{}, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return SelectedSources{}, err
	}
	w := selectedSources{ctx: ctx, root: root, capturer: NewContinuationResourceCapturer(ctx), capture: capture, selection: SelectedSources{Resources: value.Map{}, Routes: value.Map{}, Files: []string{}, Missing: []string{}}}
	if gitNames != nil {
		w.allowed = map[string]bool{}
		for _, name := range gitNames {
			if name == "" {
				continue
			}
			full := filepath.Join(root, name)
			own, err := os.Lstat(full)
			if err != nil || !own.Mode().IsRegular() {
				continue
			}
			physical, err := filepath.EvalSymlinks(full)
			if err != nil {
				continue
			}
			rel, err := w.relative(physical)
			if err == nil && rel == filepath.ToSlash(filepath.Clean(name)) {
				w.allowed[rel] = true
			}
		}
	}
	for _, path := range paths {
		if !utf8.ValidString(path) || filepath.IsAbs(path) || filepath.ToSlash(filepath.Clean(path)) != path || path == "." || path == ".." || strings.HasPrefix(path, "../") || strings.ContainsRune(path, 0) {
			return SelectedSources{}, errors.New("selected source must be a clean repository-relative UTF-8 path")
		}
		if err := w.visit(filepath.ToSlash(filepath.Clean(path)), map[string]bool{}); err != nil {
			return SelectedSources{}, err
		}
	}
	return w.selection, nil
}

func (w *selectedSources) relative(physical string) (string, error) {
	if !utf8.ValidString(physical) {
		return "", errors.New("resolved source path must be valid UTF-8")
	}
	rel, err := filepath.Rel(w.root, physical)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("selected source resolves outside the checkout")
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == ".git" {
			return "", errors.New("Git administrative paths are outside source access")
		}
	}
	return filepath.ToSlash(rel), nil
}

func (w *selectedSources) visit(logical string, ancestors map[string]bool) error {
	if !utf8.ValidString(logical) {
		return errors.New("source path must be valid UTF-8")
	}
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if w.capturer.remaining <= 0 || len(ancestors) >= resourceDepthLimit {
		return errors.New("resource traversal limit exceeded")
	}
	if _, seen := w.selection.Resources[logical]; seen {
		return nil
	}
	full := filepath.Join(w.root, filepath.FromSlash(logical))
	own, err := os.Lstat(full)
	if IsMissingResourceRoot(full, err) {
		physical, err := storage.ResolveExisting(full)
		if err != nil {
			return err
		}
		rel, err := w.relative(physical)
		if err != nil {
			return err
		}
		w.capturer.remaining--
		w.selection.Resources[logical] = value.Map{"kind": "missing"}
		w.selection.Routes[logical] = rel
		w.selection.Missing = append(w.selection.Missing, logical)
		return nil
	}
	if err != nil {
		return err
	}
	physical, err := filepath.EvalSymlinks(full)
	if err != nil {
		return err
	}
	rel, err := w.relative(physical)
	if err != nil {
		return err
	}
	info, err := os.Stat(physical)
	if err != nil {
		return err
	}
	w.selection.Routes[logical] = rel
	if info.IsDir() {
		if ancestors[physical] {
			return errors.New("cyclic resource symlink")
		}
		w.capturer.remaining--
		ancestors[physical] = true
		defer delete(ancestors, physical)
		directory, err := os.Open(physical)
		if err != nil {
			return err
		}
		entries, err := directory.ReadDir(w.capturer.remaining + 1)
		closeErr := directory.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if len(entries) > w.capturer.remaining {
			return errors.New("resource traversal limit exceeded")
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		marker := value.Map{"kind": "directory"}
		if own.Mode()&os.ModeSymlink != 0 {
			marker["link"] = physical
		}
		w.selection.Resources[logical] = marker
		for _, entry := range entries {
			if entry.Name() == ".git" {
				continue
			}
			if err := w.visit(filepath.ToSlash(filepath.Join(logical, entry.Name())), ancestors); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("selected source must be a regular file")
	}
	if w.allowed != nil && !w.allowed[rel] {
		return fmt.Errorf("selected source %s is not an admitted Git source; ignored inputs cannot be captured", logical)
	}
	resource := value.Map{"kind": "file"}
	if w.capture {
		resource, err = w.capturer.Capture(physical)
		if err != nil {
			return err
		}
		// Reject an observed final-component type/link change. Parent-directory
		// replacement can race the earlier resolution/bounds check; these
		// filesystem observations do not provide an atomic snapshot.
		if resource["kind"] != "file" || resource["link"] != nil {
			return errors.New("selected source changed during capture")
		}
		if own.Mode()&os.ModeSymlink != 0 {
			resource["link"] = physical
		}
	} else {
		w.capturer.remaining--
	}
	w.selection.Resources[logical] = resource
	w.selection.Files = append(w.selection.Files, logical)
	return nil
}

// SelectSourceTreeRoutes observes names/routes through the existing shared node
// and depth bounds, without reading source bytes or granting tool capability.
func SelectSourceTreeRoutes(ctx context.Context, directory string) (SelectedSources, error) {
	file, err := os.Open(directory)
	if err != nil {
		return SelectedSources{}, err
	}
	entries, readErr := file.ReadDir(resourceNodeLimit + 1)
	closeErr := file.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return SelectedSources{}, readErr
	}
	if closeErr != nil {
		return SelectedSources{}, closeErr
	}
	if len(entries) > resourceNodeLimit {
		return SelectedSources{}, errors.New("resource traversal limit exceeded")
	}
	roots := []string{}
	for _, entry := range entries {
		if entry.Name() != ".git" {
			roots = append(roots, entry.Name())
		}
	}
	sort.Strings(roots)
	return SelectSourcePaths(ctx, directory, roots)
}
