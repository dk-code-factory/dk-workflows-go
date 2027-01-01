package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// instructionInventory runs with the configuration read or write lock held.
// It never reads excluded files or probes validation environments.
func (l Loader) instructionInventory(ctx context.Context, directory, repository string) (SetupInventory, error) {
	var inv SetupInventory
	root, err := guidanceRoot(ctx, directory)
	if err != nil {
		return inv, err
	}
	path, err := l.admissionPath(repository, "instruction-sources")
	if err != nil {
		return inv, err
	}
	inv = SetupInventory{Directory: root, Repository: sourceIdentity(repository), Policy: SourcePolicy{"all", []string{}, []string{}}, Complete: true, Sources: []SetupSource{}}
	raw, err := storage.Read(path)
	if err == nil {
		inv.Policy, err = decodeSourcePolicy(repository, raw)
		if err != nil {
			return inv, err
		}
		inv.PolicySaved = raw["policy"] != nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return inv, err
	}
	err = inv.discoverGuidance(ctx, root, false, &SetupWork{})
	return inv, err
}

// Instructions returns metadata unless an explicit source is requested.
// Discovery reads never change adoption or the effective binding.
func (l Loader) Instructions(ctx context.Context, directory, repo, source string, discovery bool) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repo, "")...)
	if err != nil {
		return nil, err
	}
	defer release()
	inv, err := l.instructionInventory(ctx, directory, repo)
	if err != nil {
		return nil, err
	}
	if source == "" {
		if discovery {
			return nil, errors.New("discovery read requires a source path")
		}
		for i := range inv.Sources {
			inv.Sources[i].Text = ""
		}
		status := "ready"
		if !inv.Complete {
			status = "blocked"
		}
		return value.Map{"initialized": true, "status": status, "repository": inv.Repository, "policy": inv.Policy, "sources": inv.Sources, "complete": inv.Complete, "unresolved": inv.Unresolved, "host_limitations": "Host instructions remain in effect regardless of this selection."}, nil
	}
	for _, item := range inv.Sources {
		if item.Status != "inspected" && slices.Contains(inv.Policy.Include, item.Path) {
			return nil, fmt.Errorf("included instruction source unavailable or unsafe: %s", item.Path)
		}
	}
	if !sourceRelative(source) {
		return nil, errors.New("repository-relative instruction path required")
	}
	found := SetupSource{Path: source, Kind: "custom"}
	for _, s := range inv.Sources {
		if s.Path == source {
			found = s
			break
		}
	}
	if !found.Selected {
		if !discovery {
			return nil, errors.New("source is not adopted, use an explicit discovery read")
		}
		found = readSetupSource(inv.Directory, source, found.Kind, false)
	}
	if found.Status != "inspected" {
		return nil, errors.New("instruction source unavailable or unsafe")
	}
	return value.Map{"path": source, "kind": found.Kind, "selected": found.Selected, "adopted": found.Selected, "text": found.Text, "fingerprint": found.Fingerprint}, nil
}

func (l Loader) preferenceGuidance(ctx context.Context, directory, repo string) (value.Map, error) {
	inv, err := l.instructionInventory(ctx, directory, repo)
	if err != nil || len(inv.Unresolved) > 0 {
		return nil, errors.Join(err, errors.New("restore governing guidance before preference admission"))
	}
	sources := []any{}
	for _, s := range append(inv.Sources, inv.Ancestors...) {
		if s.Selected || s.Kind == "host-ancestor" {
			sources = append(sources, value.Map{"path": s.Path, "scope": s.Scope, "text": s.Text, "fingerprint": s.Fingerprint})
		}
	}
	m := value.Map{"checkout": inv.Directory, "repository": inv.Repository, "policy": inv.Policy, "sources": sources}
	m["fingerprint"] = value.MustDigest(m)
	return m, nil
}

func (l Loader) PreferenceGuidance(ctx context.Context, directory, repo string) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repo, "")...)
	if err != nil {
		return nil, err
	}
	defer release()
	return l.preferenceGuidance(ctx, directory, repo)
}

// ReviewedPreference binds a semantic review to one original request, catalog
// revision and selected source set. The catalog write still needs explicit CLI
// admission, independent of the agent's assessment.
func ReviewedPreference(proposal, guidance value.Map, request string, replies []any, review value.Map) value.Map {
	binding := value.Map{"guidance": guidance["fingerprint"], "request": value.MustDigest([]any{request, replies}), "assessment": value.MustDigest(review), "proposal": value.MustDigest(proposal)}
	return value.Merge(proposal, value.Map{"review": binding})
}

func (l Loader) CommitPreferences(ctx context.Context, id, dir, repo string, store preferences.Store, input value.Map) (value.Map, error) {
	if _, ok := input["review"]; !ok {
		return nil, errors.New("reviewed preference proposal required")
	}
	review := value.Obj(input["review"])
	proposal := value.Clone(input).(value.Map)
	delete(proposal, "review")
	if len(review) != 4 || !value.Text(review["request"]) || !value.Text(review["assessment"]) || review["proposal"] != value.MustDigest(proposal) || sourceIdentity(store.Repository) != sourceIdentity(repo) {
		return nil, errors.New("reviewed preference proposal changed")
	}
	return store.CommitRequest(ctx, id, proposal, review, func() error {
		live, err := l.preferenceGuidance(ctx, dir, repo)
		if err != nil || review["guidance"] != live["fingerprint"] {
			return errors.Join(err, errors.New("preference guidance changed, repeat review"))
		}
		return nil
	})
}
