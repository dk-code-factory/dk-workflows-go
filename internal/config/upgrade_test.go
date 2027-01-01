package config

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func upgradeFixture(t *testing.T) upgradeSession {
	t.Helper()
	return upgradeSession{loader(t), UpgradeContext{Checkout: t.TempDir(), Repository: "github.com/o/r", Origin: "github.com/o/r"}, 2}
}
func upgradeCall(t *testing.T, u upgradeSession, action string, fields value.Map) value.Map {
	t.Helper()
	result, err := u.run(t.Context(), value.Merge(fields, value.Map{"action": action}))
	if err != nil {
		t.Fatal(action, err)
	}
	return result
}

func TestUpgradeReservationAcrossRepositories(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	const n = 8
	var wg sync.WaitGroup
	results := make([]value.Map, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := u
			if i%2 != 0 {
				other.Repository = "github.com/other/repo"
				other.Origin = other.Repository
			}
			out, err := other.run(t.Context(), value.Map{"action": "upgrade-start"})
			if err != nil {
				t.Error(err)
			}
			results[i] = out
		}()
	}
	wg.Wait()
	winners := 0
	for _, result := range results {
		if result["id"] != results[0]["id"] {
			t.Fatal("different owners", result)
		}
		if result["delegation"] == "reserved" {
			winners++
			continue
		}
		if result["status"] != "waiting" || result["claim_token"] != nil || result["handoff"] != nil {
			t.Fatal(result)
		}
	}
	if winners != 1 {
		t.Fatal(winners)
	}
}

func TestUpgradeBindingRecoveryAndCancellation(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{true, false} {
		u := upgradeFixture(t)
		started := upgradeCall(t, u, "upgrade-start", nil)
		id := value.Map{"id": started["id"]}
		claim := value.Merge(id, value.Map{"claim_token": started["claim_token"]})
		if value.Obj(started["handoff"])["responsibility"] != "configuration-only" {
			t.Fatal(started)
		}
		var binding any
		terminal := "not_started"
		if bound {
			binding = "agent-old"
			terminal = "terminated"
			upgradeCall(t, u, "upgrade-bind", value.Merge(claim, value.Map{"binding": binding}))
			if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-bind", "binding": "other"})); err == nil {
				t.Fatal("replaced active agent")
			}
		}
		owner := upgradeCall(t, u, "upgrade-ownership", id)
		if owner["binding"] != binding || owner["claim_token"] != claim["claim_token"] {
			t.Fatal(owner)
		}
		evidence := value.Map{"state": "timeout", "binding": binding, "reference": "fixture-terminal-observation"}
		request := value.Merge(claim, value.Map{"action": "upgrade-recover", "evidence": evidence})
		if _, err := u.run(t.Context(), request); err == nil {
			t.Fatal("timeout treated as quiescence")
		}
		value.Obj(request["evidence"])["state"] = terminal
		changed := u
		changed.Origin = "github.com/other/repo"
		if _, err := changed.run(t.Context(), request); err == nil {
			t.Fatal("changed origin accepted")
		}
		recovered := upgradeCall(t, u, "upgrade-recover", request)
		if recovered["claim_token"] == claim["claim_token"] || recovered["delegation"] != "reserved" {
			t.Fatal(recovered)
		}
		if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-cancel", "reason": "stale"})); err == nil {
			t.Fatal("stale claim accepted")
		}
		claim["claim_token"] = recovered["claim_token"]
		upgradeCall(t, u, "upgrade-bind", value.Merge(claim, value.Map{"binding": "new-agent"}))
		upgradeCall(t, u, "upgrade-cancel", value.Merge(claim, value.Map{"reason": "Cancel before applying"}))
		if got := upgradeCall(t, u, "upgrade-check", nil); got["status"] != "upgrade_required" {
			t.Fatal(got)
		}
	}
}

func TestUpgradeBootstrapAndPrivateHistory(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	path, _ := u.ScopePath("")
	settings := value.Map{"dk-workflows:dk-config": value.Map{"instructions": "Keep user intent", "behavior": value.Map{"configuration-agent": value.Map{"override": "Use these sources"}}}, "dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": -1}}}
	if err := storage.Write(path, value.Map{"skill_defaults": settings}); err != nil {
		t.Fatal(err)
	}
	started := upgradeCall(t, u, "upgrade-start", nil)
	behavior := value.Obj(value.Obj(started["handoff"])["behavior"])
	if behavior["effective"] != "Use these sources" || !value.Equal(behavior["additional_instructions"], []string{"Keep user intent"}) {
		t.Fatal(behavior)
	}
	root, _ := u.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	if _, err := configlayout.PrivateGit(t.Context(), dir, "show", "HEAD:"+value.String(started["id"])+".json"); err != nil {
		t.Fatal(err)
	}
	if _, err := configlayout.PrivateGit(t.Context(), dir, "remote", "add", "origin", "https://example.invalid/forbidden"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.run(t.Context(), value.Map{"action": "upgrade-bind", "id": started["id"], "claim_token": started["claim_token"], "binding": "native"}); err == nil {
		t.Fatal("remote history accepted")
	}
	owner := upgradeCall(t, u, "upgrade-ownership", value.Map{"id": started["id"]})
	if owner["binding"] != nil {
		t.Fatal("rejected binding changed durable ownership", owner)
	}
}

func TestUpgradeCheckFingerprint(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	u.Upstream = "github.com/base/r"
	check := func() string {
		t.Helper()
		row := upgradeCall(t, u, "upgrade-check", nil)
		if !validationDigest.MatchString(value.String(row["fingerprint"])) {
			t.Fatal(row)
		}
		return value.String(row["fingerprint"])
	}
	first := check()
	if first != check() {
		t.Fatal("unstable fingerprint")
	}
	path, _ := u.ScopePath(u.Upstream)
	if err := storage.Write(path, value.Map{"extensions": value.Map{"custom": true}}); err != nil {
		t.Fatal(err)
	}
	second := check()
	if first == second {
		t.Fatal("upstream drift")
	}
	if err := storage.Atomic(filepath.Join(u.Checkout, "AGENTS.md"), []byte("New guidance")); err != nil {
		t.Fatal(err)
	}
	third := check()
	if second == third {
		t.Fatal("guidance drift")
	}
	if _, err := u.run(t.Context(), value.Map{"action": "upgrade-start", "fingerprint": second}); err == nil {
		t.Fatal("stale check")
	}
	status := upgradeCall(t, u, "upgrade-start", value.Map{"fingerprint": third})
	if status["fingerprint"] != third || status["delegation"] != "reserved" {
		t.Fatal(status)
	}
}

func TestUpgradeBlocksUnsettledAdmission(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	a := testAdmission("interrupted", u.Repository, value.Map{}, value.Map{"schema_version": 1})
	_, err := u.admit(t.Context(), a, func(path string, v any) error {
		if err := storage.Write(path, v); err != nil {
			return err
		}
		return errors.New("lost process after intent")
	})
	if err == nil {
		t.Fatal("expected interrupted admission")
	}
	if _, err = u.run(t.Context(), value.Map{"action": "upgrade-start"}); err == nil || !strings.Contains(err.Error(), "pending configuration admission") {
		t.Fatal(err)
	}
	if _, err = u.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if got := upgradeCall(t, u, "upgrade-check", nil); got["status"] != "upgrade_required" {
		t.Fatal(got)
	}
}
