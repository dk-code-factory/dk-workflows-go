package gitstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Inspection is separate from controller Git. Neither a caller's temporary
// index nor a checkout-specific environment can redirect the captured inputs.
type inspector struct {
	ctx        context.Context
	dir        string
	env, flags []string
}

func inspection(ctx context.Context, dir string) (inspector, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return inspector{}, err
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return inspector{}, err
	}
	g := inspector{ctx: ctx, dir: root, env: []string{}}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			g.env = append(g.env, v)
		}
	}
	g.env = append(g.env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_GRAFT_FILE="+os.DevNull)
	return g, nil
}

func (g inspector) run(args ...string) (string, error) {
	base := []string{"--no-pager", "-C", g.dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}
	cmd := exec.CommandContext(g.ctx, "git", append(append(base, g.flags...), args...)...)
	cmd.Env = g.env
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", args[0], err)
	}
	if !utf8.Valid(data) {
		return "", errors.New("commit evidence requires lossless UTF-8 text")
	}
	return string(data), nil
}

func (g inspector) optional(args ...string) (string, error) {
	s, err := g.run(args...)
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return s, err
}

func nulFields(raw string) []string {
	if raw == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
}

// Status may inspect initialized submodules, including their own clean filters.
func (g inspector) drivers(seen map[string]bool, drivers map[string]bool) error {
	if seen[g.dir] {
		return nil
	}
	seen[g.dir] = true
	keys, err := g.optional("config", "--null", "--name-only", "--get-regexp", `^filter\..*\.(clean|process|required)$`)
	if err != nil {
		return err
	}
	for _, key := range nulFields(keys) {
		drivers[key[:strings.LastIndexByte(key, '.')]] = true
	}
	stage, err := g.run("ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	for _, entry := range nulFields(stage) {
		if !strings.HasPrefix(entry, "160000 ") {
			continue
		}
		_, name, ok := strings.Cut(entry, "\t")
		if !ok || !filepath.IsLocal(name) {
			return errors.New("invalid gitlink")
		}
		path := filepath.Join(g.dir, name)
		if _, err := os.Lstat(filepath.Join(path, ".git")); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		child := g
		child.dir, err = filepath.EvalSymlinks(path)
		if err != nil || child.dir != path {
			return errors.New("ambiguous submodule checkout")
		}
		if err := child.drivers(seen, drivers); err != nil {
			return err
		}
	}
	return nil
}

func InspectChanges(ctx context.Context, dir string) (value.Map, error) {
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	top, err := g.run("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	g.dir = strings.TrimSuffix(top, "\n")
	first, err := g.changes()
	if err != nil {
		return nil, err
	}
	second, err := g.changes()
	if err != nil {
		return nil, err
	}
	if !value.Equal(first, second) {
		return nil, errors.New("local changes moved during capture")
	}
	return first, nil
}

func (g inspector) changes() (value.Map, error) {
	drivers := map[string]bool{}
	if err := g.drivers(map[string]bool{}, drivers); err != nil {
		return nil, err
	}
	disabled := []string{}
	for driver := range drivers {
		disabled = append(disabled, strings.TrimPrefix(driver, "filter."))
	}
	slices.Sort(disabled)
	for _, name := range disabled {
		d := "filter." + name
		g.flags = append(g.flags, "-c", d+".clean=", "-c", d+".process=", "-c", d+".required=false")
	}
	head, err := g.optional("rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	result := value.Map{"checkout": g.dir, "disabled_filter_drivers": disabled, "head": nil}
	flags := []string{"diff", "--submodule=short", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", "--full-index", "--ignore-submodules=none", "--no-relative"}
	staged := append(slices.Clone(flags), "--cached")
	if head != "" {
		head = strings.TrimSpace(head)
		staged = append(staged, head)
		result["head"] = head
	} else {
		if _, err := g.run("symbolic-ref", "--quiet", "HEAD"); err != nil {
			return nil, err
		}
		if ref, err := g.optional("rev-parse", "--verify", "--quiet", "HEAD"); err != nil || ref != "" {
			return nil, errors.New("HEAD must identify a commit or unborn branch")
		}
	}
	if conflict, err := g.run("ls-files", "--unmerged", "-z"); err != nil || conflict != "" {
		return nil, errors.Join(err, errors.New("resolve index conflicts before commit preparation"))
	}
	for key, args := range map[string][]string{"status": {"-c", "status.renames=false", "status", "--porcelain=v1", "-z", "--untracked-files=all"}, "staged_patch": append(staged, "--"), "unstaged_patch": append(flags, "--"), "untracked_paths": {"ls-files", "--others", "--exclude-standard", "-z"}} {
		raw, err := g.run(args...)
		if err != nil {
			return nil, err
		}
		if key == "status" || key == "untracked_paths" {
			result[key] = nulFields(raw)
		} else {
			result[key] = raw
		}
	}
	return result, nil
}

func (g inspector) resolve(ref, kind string) (string, error) {
	if !value.Text(ref) {
		return "", errors.New("commit reference required")
	}
	raw, err := g.run("rev-parse", "--verify", "--end-of-options", ref+"^{"+kind+"}")
	id := strings.TrimSpace(raw)
	if err != nil || !oid.MatchString(id) {
		return "", errors.Join(err, errors.New("invalid Git reference"))
	}
	return id, nil
}

func InspectSeries(ctx context.Context, dir, target, head string) (value.Map, error) {
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	if shallow, err := g.run("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(shallow) != "false" {
		return nil, errors.New("complete history required")
	}
	t, err := g.resolve(target, "commit")
	if err != nil {
		return nil, err
	}
	h, err := g.resolve(head, "commit")
	if err != nil {
		return nil, err
	}
	bases, err := g.run("merge-base", "--all", t, h)
	if err != nil || len(strings.Fields(bases)) != 1 {
		return nil, errors.New("unique merge base required")
	}
	base := strings.TrimSpace(bases)
	tree, err := g.resolve(h, "tree")
	if err != nil {
		return nil, err
	}
	revs, err := g.run("rev-list", "--topo-order", "--reverse", base+".."+h)
	if err != nil {
		return nil, err
	}
	commits := []any{}
	for _, id := range strings.Fields(revs) {
		metadata, err := g.run("show", "--no-patch", "--no-decorate", "--no-notes", "--no-show-signature", "--encoding=UTF-8", "--format=format:%H%x00%P%x00%an%x00%ae%x00%aI%x00%cn%x00%ce%x00%cI%x00%B", id, "--")
		if err != nil {
			return nil, err
		}
		fields := strings.Split(metadata, "\x00")
		if len(fields) != 9 || fields[0] != id {
			return nil, errors.New("invalid commit metadata")
		}
		paths, err := g.run("diff-tree", "--root", "-m", "--no-commit-id", "-r", "--no-renames", "--name-only", "-z", id, "--")
		if err != nil {
			return nil, err
		}
		names := nulFields(paths)
		slices.Sort(names)
		person := func(n int) value.Map { return value.Map{"name": fields[n], "email": fields[n+1], "date": fields[n+2]} }
		commits = append(commits, value.Map{"oid": id, "parents": strings.Fields(fields[1]), "author": person(2), "committer": person(5), "message": fields[8], "changed_paths": slices.Compact(names)})
	}
	return value.Map{"schema_version": 1, "checkout": g.dir, "target": t, "head": h, "merge_base": base, "reviewed_tree": tree, "commits": commits}, nil
}
