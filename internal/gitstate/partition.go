package gitstate

import (
	"context"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// pathDelta compares physical blob IDs and modes including symlinks,
// deletions, submodule pointers and both ends of renames.
func (g inspector) pathDelta(base, head string) (map[string]string, error) {
	raw, err := g.run("diff-tree", "--raw", "--no-commit-id", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-textconv", "-r", "-z", base, head, "--")
	if err != nil {
		return nil, err
	}
	fields := nulFields(raw)
	if len(fields)%2 != 0 {
		return nil, errors.New("truncated partition delta")
	}
	delta := map[string]string{}
	for i := 0; i < len(fields); i += 2 {
		name := fields[i+1]
		if name == "" || delta[name] != "" || !strings.HasPrefix(fields[i], ":") {
			return nil, errors.New("invalid partition delta")
		}
		delta[name] = fields[i]
	}
	return delta, nil
}

// VerifyPartition checks a topologically ordered sequence of proposed draft
// heads and a final source cleanup commit. Each changed path belongs to one
// boundary, so composing the deltas yields exactly the original tree.
func VerifyPartition(ctx context.Context, dir, target, head, source, base string, parts []any) (value.Map, error) {
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	if !oid.MatchString(target) || !oid.MatchString(head) || len(parts) < 2 || source == base || source == "" || base == "" {
		return nil, errors.New("partition needs exact source, target and at least two branches")
	}
	if shallow, err := g.run("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(shallow) != "false" {
		return nil, errors.New("complete partition history required")
	}
	if _, err := g.run("merge-base", "--is-ancestor", target, head); err != nil {
		return nil, errors.New("refresh source against current default target before splitting")
	}
	remaining, err := g.pathDelta(target, head)
	if err != nil {
		return nil, err
	}
	original, err := g.resolve(head, "tree")
	if err != nil {
		return nil, err
	}
	tips := map[string]string{base: target}
	boundaries := []any{}
	for i, item := range parts {
		row := value.Obj(item)
		branch, parent, commit := value.String(row["branch"]), value.String(row["base"]), value.String(row["head"])
		last := i == len(parts)-1
		if branch == "" || strings.HasPrefix(branch, "-") || tips[branch] != "" || tips[parent] == "" || !oid.MatchString(commit) || last != (branch == source) || last && parent != base {
			return nil, errors.New("invalid partition order, branch or dependency")
		}
		if _, err := g.run("check-ref-format", "refs/heads/"+branch); err != nil {
			return nil, err
		}
		expected := tips[parent]
		if last {
			expected = head
		}
		parents, err := g.run("show", "-s", "--format=%P", commit, "--")
		if err != nil || strings.TrimSpace(parents) != expected {
			return nil, errors.New("partition commit must have exactly its dependency or original source as parent")
		}
		delta, err := g.pathDelta(tips[parent], commit)
		if err != nil || len(delta) == 0 {
			return nil, errors.Join(err, errors.New("empty partition boundary"))
		}
		paths := []string{}
		for path, entry := range delta {
			if remaining[path] != entry {
				return nil, fmt.Errorf("partition overlaps or changes original path %q", path)
			}
			delete(remaining, path)
			paths = append(paths, path)
		}
		slices.Sort(paths)
		tree, err := g.resolve(commit, "tree")
		if err != nil {
			return nil, err
		}
		lease := ""
		if last {
			lease = head
		}
		boundaries = append(boundaries, value.Map{"branch": branch, "base": parent, "target": tips[parent], "head": commit, "tree": tree, "paths": paths, "lease": lease})
		tips[branch] = commit
	}
	if len(remaining) > 0 {
		return nil, errors.New("partition omits original changes")
	}
	return value.Map{"head": head, "target": target, "tree": original, "boundaries": boundaries}, nil
}

// PreparePartition writes only unreferenced objects. Keep the checkout HEAD,
// worktree and index intact, including staged changes made by another writer.
func PreparePartition(ctx context.Context, dir, target, head, source, base string, parts []any, rules CommitRules) ([]any, error) {
	if len(parts) < 2 || !oid.MatchString(target) || !oid.MatchString(head) {
		return nil, errors.New("exact partition heads and boundaries required")
	}
	if err := workspaceEnvironment(); err != nil {
		return nil, err
	}
	series, err := InspectSeries(ctx, dir, target, head)
	if err != nil {
		return nil, err
	}
	var author value.Map
	for _, raw := range value.List(series["commits"]) {
		commit := value.Obj(raw)
		who := value.Obj(commit["author"])
		if author != nil && (who["name"] != author["name"] || who["email"] != author["email"]) || len(commitTrailers(value.String(commit["message"]))) > 0 {
			return nil, errors.New("prepare attributed commits separately for multiple authors or original trailers")
		}
		author = who
	}
	files, err := integrationTree(ctx, dir, head)
	if err != nil {
		return nil, err
	}
	original, err := integrationTree(ctx, dir, target)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "partition-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	tips := map[string]string{base: target}
	result := []any{}
	for i, raw := range parts {
		row := value.Merge(value.Obj(raw), value.Map{})
		branch, parent := value.String(row["branch"]), value.String(row["base"])
		last := i == len(parts)-1
		if branch == "" || tips[branch] != "" || tips[parent] == "" || last != (branch == source) || last && parent != base || row["head"] != nil {
			return nil, errors.New("invalid partition order or preexisting commit")
		}
		msg := value.String(row["message"])
		if err := rules.Message(msg); err != nil {
			return nil, err
		}
		selected := map[string]IntegrationFile{}
		for _, rawPath := range value.List(row["paths"]) {
			path := value.String(rawPath)
			if !safeWorkspacePath(path) || files[path] == original[path] {
				return nil, errors.New("expected a changed path")
			}
			if _, dup := selected[path]; dup {
				return nil, errors.New("duplicate partition path")
			}
			selected[path] = files[path]
		}
		if len(selected) == 0 {
			return nil, errors.New("empty partition")
		}
		tree, err := integrationIndexTree(ctx, dir, filepath.Join(tmp, fmt.Sprintf("index-%d", i)), tips[parent], selected)
		if err != nil {
			return nil, err
		}
		from := tips[parent]
		if last {
			from = head
		}
		commit, err := tasks.ControllerCommitTree(ctx, dir, tree, from, msg, author)
		if err != nil {
			return nil, err
		}
		tips[branch], row["head"] = commit, commit
		delete(row, "paths")
		delete(row, "message")
		result = append(result, row)
	}
	if _, err := VerifyPartition(ctx, dir, target, head, source, base, result); err != nil {
		return nil, err
	}
	return result, nil
}
