package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func preferenceRecord(id, owner string) value.Map {
	scope := value.Map{"type": "user"}
	if owner != "" {
		scope = value.Map{"type": "repo", "repository": domainIdentity(owner)}
	}
	return value.Map{"id": id, "owner": scope, "prompt": "Prompt for " + id, "scope": value.Map{"include": []any{value.Map{"type": "glob", "path": "src/**/*.go"}}}}
}
func preferenceCommit(proposal value.Map) value.Map {
	return value.Map{"domain": "preferences", "scope": "catalog", "action": "commit", "proposal": proposal}
}
func TestUpgradeScopedPreferences(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	foreign, err := preferences.New(u.Locations, u.Checkout, "remote:github.com/other/r")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := foreign.Prepare(value.Map{"upsert": []any{preferenceRecord("foreign", "github.com/other/r"), preferenceRecord("unrelated", "")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = foreign.Commit(t.Context(), seed); err != nil {
		t.Fatal(err)
	}
	store, err := preferences.New(u.Locations, u.Checkout, domainIdentity(u.Repository))
	if err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	if _, err = u.run(t.Context(), value.Map{"action": "upgrade-preferences", "id": claim["id"]}); err == nil {
		t.Fatal("catalog disclosed without claim")
	}
	visible := upgradeCall(t, u, "upgrade-preferences", claim)
	if records := value.List(value.Obj(visible["context"])["records"]); len(records) != 1 || value.Obj(records[0])["id"] != "unrelated" {
		t.Fatal(visible)
	}
	proposal := upgradeCall(t, u, "upgrade-preferences", value.Merge(claim, value.Map{"changes": value.Map{"upsert": []any{preferenceRecord("local", u.Repository), preferenceRecord("shared", "")}}}))
	review := translationProposal(t, u, claim, []any{preferenceCommit(proposal)})
	upgradeCall(t, u, "upgrade-prepare", review)
	if _, err = store.Read(); err == nil {
		t.Fatal("read during upgrade")
	}
	stop := errors.New("lost catalog receipt")
	err = configlayout.Upgrade(t.Context(), u.Locations, u.target, true, func(h configlayout.History) error {
		_, err := u.apply(t.Context(), h, h.Records[value.String(claim["id"])], func(path string, data []byte) error {
			if err := writeDomain(path, data); err != nil {
				return err
			}
			return stop
		})
		return err
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	// A revision 1 reader must still reject the simulated future history.
	if _, err = store.Read(); err == nil {
		t.Fatal("revision 1 reader accepted future history")
	}
	catalog, err := storage.Read(store.Path)
	if err != nil || len(value.List(catalog["records"])) != 4 || !value.Equal(catalog["revision"], 2) {
		t.Fatal(catalog, err)
	}
	retained := preferenceRecords(catalog)
	for _, raw := range value.List(value.Obj(seed["changes"])["upsert"]) {
		if !value.Equal(retained[value.String(value.Obj(raw)["id"])], raw) {
			t.Fatal("unrelated preference changed")
		}
	}
	root, _ := u.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	id := value.String(claim["id"]) + ".json"
	for _, file := range []string{filepath.Join(dir, id), filepath.Join(dir, "upgrade-journals", id)} {
		data, err := os.ReadFile(file)
		if err != nil || bytes.Contains(data, []byte("Prompt for foreign")) || bytes.Contains(data, []byte("Prompt for unrelated")) {
			t.Fatal("unexpected catalog context in history", file, err)
		}
	}
	u.target++
	later := reserveTranslation(t, u)
	sources := upgradeCall(t, u, "upgrade-sources", value.Map{"id": later["id"]})
	seen := value.Map{}
	for _, raw := range value.List(sources["candidates"]) {
		d := value.Obj(raw)
		path := value.List(d["path"])
		if len(path) != 1 {
			t.Fatal(d)
		}
		seen[value.String(path[0])] = d["repository"]
	}
	if !value.Equal(seen, value.Map{"shared": "", "local": u.Repository}) {
		t.Fatal(seen)
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, later, []any{}))
	upgradeCall(t, u, "upgrade-apply", later)
}

func TestPreferenceBatchScopeAndRevision(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	store, err := preferences.New(u.Locations, u.Checkout, domainIdentity(u.Repository))
	if err != nil {
		t.Fatal(err)
	}
	op, err := store.Prepare(value.Map{"upsert": []any{preferenceRecord("local", u.Repository)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = u.PrepareBatch("pref", "Commit preference", u.Repository, "", []any{preferenceCommit(op)}); err == nil {
		t.Fatal("ordinary batch bypassed preference command")
	}
	claim := reserveTranslation(t, u)
	prepare := func(p value.Map) error {
		_, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-prepare", "operations": []any{preferenceCommit(p)}}))
		return err
	}
	for _, change := range []value.Map{{"repository": "remote:github.com/other/r"}, {"revision": 1}, {"reused": []any{value.Map{"id": "other"}}}, {"changes": value.Map{"upsert": []any{preferenceRecord("foreign", "github.com/other/r")}}}} {
		if err = prepare(value.Merge(op, change)); err == nil {
			t.Fatal(change)
		}
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{preferenceCommit(op)}))
	changed := value.Map{"version": 1, "revision": 1, "records": []any{}}
	if err = storage.Write(store.Path, changed); err != nil {
		t.Fatal(err)
	}
	if _, err = u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-apply"})); err == nil {
		t.Fatal("accepted stale catalog")
	}
	current, err := storage.Read(store.Path)
	if err != nil || !value.Equal(current, changed) {
		t.Fatal(current, err)
	}
}
