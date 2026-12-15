package tasks

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"io"
	"os"
	"path/filepath"
	"sort"
	"unicode/utf8"
)

func ProjectInputTree(ctx context.Context, directory string) (SelectedSources, error) {
	if !utf8.ValidString(directory) {
		return SelectedSources{}, errors.New("project directory must be valid UTF-8")
	}
	tree := SelectedSources{Resources: value.Map{}, Routes: value.Map{}, Files: []string{}, Missing: []string{}}
	remaining, bytesRemaining := 100000, 128<<20
	var visit func(string, int) error
	visit = func(relative string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth >= 256 || remaining <= 0 {
			return errors.New("project input tree exceeds traversal bound")
		}
		if !utf8.ValidString(relative) {
			return errors.New("project input tree names must be valid UTF-8")
		}
		remaining--
		path := filepath.Join(directory, filepath.FromSlash(relative))
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if !utf8.ValidString(target) {
				return errors.New("project input tree links must be valid UTF-8")
			}
			tree.Resources[relative] = value.Map{"kind": "symlink", "target": target}
		case info.IsDir():
			if relative != "" {
				tree.Resources[relative] = value.Map{"kind": "directory"}
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			entries, readErr := file.ReadDir(remaining + 1)
			closeErr := file.Close()
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return readErr
			}
			if closeErr != nil {
				return closeErr
			}
			if len(entries) > remaining {
				return errors.New("project input tree exceeds traversal bound")
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, entry := range entries {
				if entry.Name() != ".git" {
					if err := visit(filepath.ToSlash(filepath.Join(relative, entry.Name())), depth+1); err != nil {
						return err
					}
				}
			}
		case info.Mode().IsRegular():
			data, mode, err := storage.ReadRegular(path, 8<<20)
			if err != nil {
				return err
			}
			bytesRemaining -= len(data)
			if bytesRemaining < 0 {
				return errors.New("project input tree exceeds byte bound")
			}
			tree.Resources[relative] = value.Map{"kind": "file", "sha256": value.Hash(data), "mode": uint32(mode)}
			tree.Routes[relative] = relative
			tree.Files = append(tree.Files, relative)
		default:
			return errors.New("project input tree contains unsupported special files")
		}
		return nil
	}
	err := visit("", 0)
	return tree, err
}

// SourceEffectTree adds full directory metadata to the unchanged project tree.
func SourceEffectTree(ctx context.Context, directory string) (SelectedSources, error) {
	tree, err := ProjectInputTree(ctx, directory)
	if err != nil {
		return tree, err
	}
	for path, resource := range tree.Resources {
		kind := value.Obj(resource)["kind"]
		if kind == "file" {
			info, err := os.Lstat(filepath.Join(directory, filepath.FromSlash(path)))
			if err != nil {
				return tree, err
			}
			if !info.Mode().IsRegular() {
				return tree, errors.New("source endpoint changed during observation")
			}
			value.Obj(resource)["mode"] = uint32(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
			continue
		}
		if kind != "directory" {
			continue
		}
		info, err := os.Lstat(filepath.Join(directory, filepath.FromSlash(path)))
		if err != nil {
			return tree, err
		}
		if !info.IsDir() {
			return tree, errors.New("source directory changed during observation")
		}
		tree.Resources[path] = value.Map{"kind": "directory", "mode": uint32(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))}
	}
	info, err := os.Stat(directory)
	if err != nil {
		return tree, err
	}
	if !info.IsDir() {
		return tree, errors.New("source root changed during observation")
	}
	tree.Resources["."] = value.Map{"kind": "source-root", "mode": uint32(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))}
	return tree, ctx.Err()
}
