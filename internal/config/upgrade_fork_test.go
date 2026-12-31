package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func forkUpgrade(t *testing.T) upgradeSession {
	t.Helper()
	u := upgradeFixture(t)
	u.HeadRepository = u.Repository
	u.Upstream = "github.com/base/repo"
	u.PR = "https://" + u.Upstream + "/pull/1"
	return u
}

func TestForkUpgradeOwners(t *testing.T) {
	t.Parallel()
	u := forkUpgrade(t)
	for _, head := range []string{"", u.Upstream} {
		wrong := u
		wrong.HeadRepository = head
		if _, err := wrong.run(t.Context(), value.Map{"action": "upgrade-start"}); err == nil {
			t.Fatal("accepted unverified head")
		}
	}
	headCI, _ := u.domainPath("ci-exceptions", u.Repository)
	baseCI, _ := u.domainPath("ci-exceptions", u.Upstream)
	sentinel := []byte("outside selected PR")
	if err := storage.Atomic(headCI, sentinel); err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	ops := []any{
		value.Map{"scope": "repo", "domain": "ci-exceptions", "action": "add", "value": value.Map{"kind": "pipeline", "workflow": ".github/workflows/test.yml", "job": nil, "test": nil, "signature": nil, "reason": "Known failure"}},
		value.Map{"scope": "repo", "domain": "completion", "action": "set", "value": "Head instructions"},
	}
	if _, err := u.PrepareBatchForPR("ordinary", "set", u.Repository, u.Upstream, u.PR, ops); err == nil {
		t.Fatal("ordinary batch acquired cross-repository scope")
	}
	proposal := translationProposal(t, u, claim, ops)
	upgradeCall(t, u, "upgrade-prepare", proposal)
	changed := u
	changed.HeadRepository = u.Upstream
	if _, err := changed.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-apply"})); err == nil {
		t.Fatal("accepted changed PR head owner")
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	if got, err := storage.Read(baseCI); err != nil || got["identity"] != domainIdentity(u.Upstream) {
		t.Fatal(got, err)
	}
	if got, err := os.ReadFile(headCI); err != nil || !bytes.Equal(got, sentinel) {
		t.Fatal(string(got), err)
	}
	head, _ := u.domainPath("completion", u.Repository)
	if got, err := os.ReadFile(head); err != nil || string(got) != "Head instructions" {
		t.Fatal(string(got), err)
	}
	base, _ := u.domainPath("completion", u.Upstream)
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal("base completion changed", err)
	}
	if got := upgradeCall(t, u, "upgrade-check", nil); got["status"] != "ready" {
		t.Fatal(got)
	}
	if err := os.Remove(headCI); err != nil {
		t.Fatal(err)
	}
	plain := u
	plain.PR, plain.HeadRepository = "", ""
	if got := upgradeCall(t, plain, "upgrade-check", nil); !value.Equal(got["scopes"], []string{"ci:" + u.Repository}) {
		t.Fatal(got)
	}
	u.target++
	next := reserveTranslation(t, u)
	assessment := translationProposal(t, u, next, []any{})
	upgradeCall(t, u, "upgrade-prepare", assessment)
	upgradeCall(t, u, "upgrade-apply", next)
}

func TestForkUpgradeLegacyHistory(t *testing.T) {
	t.Parallel()
	u := forkUpgrade(t)
	baseCI, _ := u.domainPath("ci-exceptions", u.Upstream)
	fields := value.Map{"kind": "pipeline", "workflow": ".github/workflows/test.yml", "job": nil, "test": nil, "signature": nil, "reason": "Explicit existing exception."}
	entry, _ := exceptionEntry(fields)
	if err := storage.Write(baseCI, value.Map{"schema_version": 1, "identity": domainIdentity(u.Upstream), "entries": []any{entry}}); err != nil {
		t.Fatal(err)
	}
	root, _ := u.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	id := "cfg-abcdef0123456789abcdef0123456789"
	file := filepath.Join(dir, id+".json")
	original := u.contextValue()
	original["checkout"] = filepath.Join(t.TempDir(), "removed")
	decision := value.Map{"id": "original", "operation": 0, "path": []any{entry["id"]}, "after": value.Map{"present": true, "value": entry}}
	row := value.Map{"id": id, "context": original, "status": "applied", "ask": "Retain base exception", "assessment": value.Map{"summary": "Keep this exception"}, "operations": []any{value.Map{"scope": "repo", "domain": "ci-exceptions", "action": "add", "value": fields}}, "decisions": []any{decision}}
	row["progress"] = []any{value.Map{"receipt": value.Map{"path": baseCI}}}
	if err := storage.Write(file, row); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(file)
	claim := reserveTranslation(t, u)
	sources := upgradeCall(t, u, "upgrade-sources", value.Map{"id": claim["id"]})
	candidates := value.List(sources["candidates"])
	if len(candidates) != 1 || value.Obj(candidates[0])["repository"] != u.Upstream {
		t.Fatal(candidates)
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{}))
	upgradeCall(t, u, "upgrade-apply", claim)
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Fatal("legacy history changed", err)
	}
}
