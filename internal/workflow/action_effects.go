package workflow

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
)

func verifyPlannedSources(tree tasks.SelectedSources, changes []policies.Change, after bool) error {
	if changes == nil {
		return nil
	}
	for _, c := range changes {
		path, hash, mode := c.Path, c.Before, c.BeforeMode
		if c.Kind == "rename" {
			path = c.PreviousPath
			if !after {
				if _, exists := tree.Resources[c.Path]; exists {
					return errors.New("rename target contains existing foreign source")
				}
			}
		}
		if after {
			path, hash, mode = c.Path, c.After, c.AfterMode
		}
		raw, present := tree.Resources[path]
		entry := value.Obj(raw)
		if hash == "" {
			if present {
				return errors.New("planned absent source exists; needs-refresh")
			}
			continue
		}
		// projectInputTree records os.FileMode; only the permission/executable bits
		// belong to this regular-file effect contract.
		if !present || entry["kind"] != "file" || entry["sha256"] != hash || !value.Equal(entry["mode"], mode) {
			return errors.New("planned source bytes/mode changed; needs-refresh")
		}
		if after && c.Kind == "rename" {
			if _, exists := tree.Resources[c.PreviousPath]; exists {
				return errors.New("rename original remains; needs-reconciliation")
			}
		}
	}
	return nil
}
func verifySourceEffects(before, after tasks.SelectedSources, changes []policies.Change) error {
	if changes == nil {
		if !value.Equal(before, after) {
			return errors.New("unplanned source effect requires reconciliation")
		}
		return nil
	}
	expected := value.Merge(before.Resources, value.Map{})
	for _, c := range changes {
		if c.Kind == "rename" {
			delete(expected, c.PreviousPath)
		}
		if c.Kind == "delete" {
			delete(expected, c.Path)
		} else {
			expected[c.Path] = value.Map{"kind": "file", "sha256": c.After, "mode": c.AfterMode}
			// Only missing ancestors necessary for a declared destination may be
			// created, with ordinary 0755 directory permissions. Existing parents
			// remain exact resources, including the source-root marker; unrelated
			// directories are never exempted.
			for parent := filepath.ToSlash(filepath.Dir(c.Path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
				if _, exists := before.Resources[parent]; exists {
					break
				}
				expected[parent] = value.Map{"kind": "directory", "mode": uint32(0755)}
			}
		}
	}
	if !value.Equal(expected, after.Resources) {
		return errors.New("source effect expanded or differs from exact plan; needs-reconciliation")
	}
	return verifyPlannedSources(after, changes, true)
}

// Source-only callbacks cannot claim a clean effect after index/history changes.
// Observe and preserve the actual post-state rather than attempting rollback.
func sourceIndexEvidence(ctx context.Context, directory string) (value.Map, error) {
	var err error
	directory, err = filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	for parent := directory; ; parent = filepath.Dir(parent) {
		if _, err := os.Lstat(filepath.Join(parent, ".git")); err == nil {
			observed, err := gitstate.InspectWorkspace(ctx, parent)
			if err != nil {
				return nil, err
			}
			entries := value.Map{}
			for path, file := range observed.Files {
				if len(file.Index) > 0 {
					entries[path] = file.Index
				}
			}
			return value.Map{"head": observed.Head, "ref": observed.Ref, "staged": observed.Staged, "entries": entries}, nil
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return value.Map{"kind": "no-git-index"}, nil
}

// Check known effect endpoints against the same capability selection as brokered
// source tools. Trusted project code is not an OS sandbox; this validates the
// controller's declared plan before that code is allowed to execute.
type declaredSourceEffects struct {
	Physical []policies.Change
	Gated    []policies.Change
	Routes   value.Map
}

func validateDeclaredEffects(ctx context.Context, directory string, request Request, changes []policies.Change) error {
	_, err := resolveDeclaredEffects(ctx, directory, request, changes)
	return err
}

// Resolve each effect independently. Capability and human-policy scope include
// both logical and physical endpoints; the exact tree proof uses physical names.
// The immutable declaration/recipe is retained separately from this observation.
func resolveDeclaredEffects(ctx context.Context, directory string, request Request, changes []policies.Change) (declaredSourceEffects, error) {
	resolved := declaredSourceEffects{Routes: value.Map{}}
	if changes == nil {
		return resolved, nil
	}
	resolved.Physical, resolved.Gated = []policies.Change{}, []policies.Change{}
	if err := (policies.Action{Boundary: "apply", Changes: changes, Evidence: value.MustDigest(changes)}).Validate(); err != nil {
		return resolved, err
	}
	for _, change := range changes {
		if len(change.Aliases) != 0 {
			return resolved, errors.New("declared source aliases must be derived by the controller")
		}
		physical := change
		endpoints := []string{change.Path}
		if change.PreviousPath != "" {
			endpoints = append(endpoints, change.PreviousPath)
		}
		for _, endpoint := range endpoints {
			if !sourceSelected(endpoint, sourcePaths(request)) {
				return resolved, errors.New("declared source effect outside assigned source scope")
			}
			if request.sourceFiles != nil && !request.sourceFiles[endpoint] {
				return resolved, errors.New("declared source effect outside captured tool allowlist")
			}
			selected, err := tasks.SelectSourcePaths(ctx, directory, []string{endpoint})
			if err != nil {
				return resolved, err
			}
			route := value.String(selected.Routes[endpoint])
			if route == "" {
				return resolved, errors.New("declared source effect route unavailable")
			}
			if !sourceSelected(route, sourcePaths(request)) || request.sourceFiles != nil && !request.sourceFiles[route] {
				return resolved, errors.New("declared source effect alias outside assigned source capability")
			}
			resolved.Routes[endpoint] = route
			if endpoint == change.Path {
				physical.Path = route
			} else {
				physical.PreviousPath = route
			}
		}
		resolved.Physical = append(resolved.Physical, physical)
		effect := physical
		if change.Path != physical.Path {
			effect.Aliases = append(effect.Aliases, change.Path)
		}
		if change.PreviousPath != physical.PreviousPath && change.PreviousPath != "" {
			effect.Aliases = append(effect.Aliases, change.PreviousPath)
		}
		resolved.Gated = append(resolved.Gated, effect)
	}
	// Physical overlap or aliases resolving a rename onto itself cannot describe
	// one exact executable plan. Reject before entering trusted callback code.
	for _, effects := range [][]policies.Change{resolved.Physical, resolved.Gated} {
		if err := (policies.Action{Boundary: "apply", Changes: effects, Evidence: value.MustDigest(resolved.Routes)}).Validate(); err != nil {
			return resolved, err
		}
	}
	return resolved, nil
}

// Root metadata belongs to source-effect observation only. Keep the existing
// project/native input-tree representation and historical fingerprints intact.
func sourceEffectTree(ctx context.Context, directory string) (tasks.SelectedSources, error) {
	tree, err := projectInputTree(ctx, directory)
	if err != nil {
		return tree, err
	}
	// Only effect proof observes full directory modes. Keep ordinary project
	// capture's historical representation, and never follow a newly replaced link.
	for path, resource := range tree.Resources {
		if value.Obj(resource)["kind"] != "directory" {
			continue
		}
		info, err := os.Lstat(filepath.Join(directory, filepath.FromSlash(path)))
		if err != nil {
			return tree, err
		}
		if !info.IsDir() {
			return tree, errors.New("source-effect directory changed during observation")
		}
		tree.Resources[path] = value.Map{"kind": "directory", "mode": sourceDirectoryMode(info)}
	}
	info, err := os.Stat(directory)
	if err != nil {
		return tree, err
	}
	if !info.IsDir() {
		return tree, errors.New("source-effect root is not a directory")
	}
	tree.Resources["."] = value.Map{"kind": "source-root", "mode": sourceDirectoryMode(info)}
	return tree, ctx.Err()
}

func sourceDirectoryMode(info os.FileInfo) uint32 {
	return uint32(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
}
