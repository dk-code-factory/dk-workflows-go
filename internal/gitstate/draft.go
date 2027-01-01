package gitstate

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DraftContext keeps the worktree assessment transient. Untracked content is
// fingerprinted for drift, never automatically attached to the prompt.
func DraftContext(ctx context.Context, dir, explicitTemplate string) (value.Map, error) {
	changes, err := InspectChanges(ctx, dir)
	if err != nil {
		return nil, err
	}
	root := value.String(changes["checkout"])
	g, err := inspection(ctx, root)
	if err != nil {
		return nil, err
	}
	evidence := value.Map{"changes": changes}
	if head := value.String(changes["head"]); head != "" {
		history, err := g.run("log", "--no-show-signature", "--no-merges", "-20", "--format=commit %H%nAuthor: %an%n%B", head, "--")
		if err != nil {
			return nil, err
		}
		evidence["recent_commits"] = history
	}
	fingerprints := value.Map{}
	for _, path := range changes["untracked_paths"].([]string) {
		raw, mode, err := storage.ReadRegular(filepath.Join(root, path), 32<<20)
		if err != nil {
			return nil, err
		}
		fingerprints[path] = value.Map{"digest": value.Hash(raw), "mode": mode.String()}
	}
	evidence["untracked"] = fingerprints
	path := explicitTemplate
	if path == "" {
		configured, err := g.optional("config", "--path", "--get", "commit.template")
		if err != nil {
			return nil, err
		}
		path = strings.TrimSuffix(configured, "\n")
		if path != "" {
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, err
			}
			rel, err := filepath.Rel(root, resolved)
			if err != nil || !filepath.IsLocal(rel) || rel == ".git" || strings.HasPrefix(rel, ".git/") {
				return nil, errors.New("pass an external commit template explicitly with --template")
			}
			path = resolved
		}
	}
	if path != "" {
		raw, _, err := storage.ReadRegular(path, 1<<20)
		if err != nil || !utf8.Valid(raw) {
			return nil, errors.Join(err, errors.New("readable UTF-8 commit template required"))
		}
		evidence["template"] = value.Map{"path": path, "text": string(raw)}
	}
	return evidence, nil
}
