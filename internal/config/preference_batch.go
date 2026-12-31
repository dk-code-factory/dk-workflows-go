package config

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func preferenceRecords(saved any) value.Map {
	records := value.Map{}
	for _, raw := range value.List(value.Obj(saved)["records"]) {
		records[value.String(value.Obj(raw)["id"])] = raw
	}
	return records
}

func projectPreferences(op value.Map, repository string, raw []byte) ([]byte, error) {
	if len(op) != 4 || op["scope"] != "catalog" || op["action"] != "commit" || value.Obj(op["proposal"]) == nil {
		return nil, errors.New("prepared preference commit required")
	}
	catalog := value.Map{"version": 1, "revision": 0, "records": []any{}}
	if raw != nil {
		var err error
		catalog, err = value.Object(raw)
		if err != nil {
			return nil, err
		}
	}
	store := preferences.Store{Repository: domainIdentity(repository)}
	next, changed, err := store.Project(catalog, value.Obj(op["proposal"]))
	if err != nil || !changed {
		return raw, err
	}
	data, err := value.Canonical(next)
	return append(data, '\n'), err
}

// Retain only touched records. The catalog can contain unrelated private
// preferences from any repository that shares the user's configuration.
func preferenceChanges(op value.Map, repository string, old any) ([]any, error) {
	var raw []byte
	var err error
	if old != nil {
		raw, err = value.Canonical(old)
		if err != nil {
			return nil, err
		}
	}
	next, err := projectPreferences(op, repository, raw)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return []any{}, nil
	}
	saved, err := value.Object(next)
	if err != nil {
		return nil, err
	}
	left, right := preferenceRecords(old), preferenceRecords(saved)
	ids := []string{}
	for id := range left {
		ids = append(ids, id)
	}
	for id := range right {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	changes := []any{}
	for _, id := range slices.Compact(ids) {
		if value.Equal(left[id], right[id]) {
			continue
		}
		change := value.Map{"id": id}
		if left[id] != nil {
			change["before"] = left[id]
		}
		if right[id] != nil {
			change["after"] = right[id]
		}
		changes = append(changes, change)
	}
	return changes, nil
}

// Only a bound upgrade owner may prepare against the catalog under the
// history lock. Normal preference readers remain blocked.
func (u upgradeSession) preferenceProposal(input value.Map) (value.Map, error) {
	store, err := preferences.New(u.Locations, u.Checkout, domainIdentity(u.Repository))
	if err != nil {
		return nil, err
	}
	raw, err := domainBytes(store.Path)
	if err != nil {
		return nil, err
	}
	catalog := value.Map{"version": 1, "revision": 0, "records": []any{}}
	if raw != nil {
		catalog, err = value.Object(raw)
		if err != nil {
			return nil, err
		}
	}
	changes := value.Map{}
	if v, ok := input["changes"]; ok {
		changes = value.Obj(v)
	}
	return store.PrepareCatalog(catalog, changes)
}
