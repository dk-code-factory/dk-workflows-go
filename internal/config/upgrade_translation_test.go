package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func reserveTranslation(t *testing.T, u upgradeSession) value.Map {
	t.Helper()
	start := upgradeCall(t, u, "upgrade-start", nil)
	claim := value.Map{"id": start["id"], "claim_token": start["claim_token"]}
	if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-prepare", "operations": []any{}})); err == nil {
		t.Fatal("unbound worker prepared an upgrade")
	}
	upgradeCall(t, u, "upgrade-bind", value.Merge(claim, value.Map{"binding": "fixture-native-agent"}))
	return claim
}

func translationProposal(t *testing.T, u upgradeSession, claim value.Map, ops any) value.Map {
	t.Helper()
	input := value.Merge(claim, value.Map{"operations": ops})
	preview := upgradeCall(t, u, "upgrade-prepare", input)
	if preview["status"] != "assessment_required" {
		t.Fatal(preview)
	}
	reviewed, lineage := []any{}, []any{}
	for _, raw := range value.List(preview["candidates"]) {
		d := value.Obj(raw)
		reviewed = append(reviewed, decisionKey(value.String(d["request"]), value.String(d["id"])))
		targets := []any{}
		disposition := "preserved"
		path := value.List(d["path"])
		switch path[len(path)-1] {
		case "old_limit":
			if value.Obj(d["after"])["present"] != true {
				break
			}
			disposition = "translated"
			for _, change := range value.List(preview["decisions"]) {
				if value.Obj(value.Obj(change)["after"])["present"] == true {
					targets = append(targets, value.Obj(change)["id"])
				}
			}
		case "removed":
			disposition = "retired"
		}
		lineage = append(lineage, value.Map{"request": d["request"], "decision": d["id"], "targets": targets, "disposition": disposition, "evidence": "Original configuration decision"})
	}
	input["assessment"] = value.Map{"fingerprint": preview["fingerprint"], "summary": "Reviewed every active intent", "reviewed": reviewed, "relations": []any{}, "unresolved": []any{}}
	input["lineage"] = lineage
	return input
}

func TestUpgradeTranslationAndOriginFreshness(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	path, _ := u.ScopePath(u.Repository)
	untouched := "private unrecorded value"
	original := value.Map{"extensions": value.Map{"unrecorded": untouched, "old_limit": 41, "removed": true}}
	if err := storage.Write(path, original); err != nil {
		t.Fatal(err)
	}
	root, _ := u.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	id := "cfg-abcdef0123456789abcdef0123456789"
	source := value.Map{"id": id, "context": u.contextValue(), "status": "applied", "ask": "Use 41 for both limits and retire the toggle", "assessment": value.Map{"summary": "Keep limits"}, "operations": []any{value.Map{"domain": "workflow", "scope": "repo"}}}
	decisions := []any{}
	for _, key := range []string{"old_limit", "removed"} {
		decisions = append(decisions, value.Map{"id": key, "path": []any{"extensions", key}, "operation": 0, "after": value.Map{"present": true, "value": value.Obj(original["extensions"])[key]}})
	}
	source["decisions"] = decisions
	file := filepath.Join(dir, id+".json")
	if err := storage.Write(file, source); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(file)
	claim := reserveTranslation(t, u)
	target := value.Map{"extensions": value.Map{"unrecorded": untouched, "connection_limit": 41, "request_limit": 41}}
	ops := []any{value.Map{"domain": "workflow", "scope": "repo", "action": "set", "value": target}}
	proposal := translationProposal(t, u, claim, ops)
	if _, err := u.run(t.Context(), value.Merge(proposal, value.Map{"action": "upgrade-prepare", "lineage": []any{}})); err == nil {
		t.Fatal("incomplete lineage accepted")
	}
	upgradeCall(t, u, "upgrade-prepare", proposal)
	retained, _ := os.ReadFile(filepath.Join(dir, value.String(claim["id"])+".json"))
	if bytes.Contains(retained, []byte(untouched)) {
		t.Fatal("unrecorded values copied into history")
	}
	if status := upgradeCall(t, u, "upgrade-resume", value.Map{"id": claim["id"]}); status["admission"] != "reusable" {
		t.Fatal(status)
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	if current, err := storage.Read(path); err != nil || !value.Equal(current, target) {
		t.Fatal(current, err)
	}
	if current, err := os.ReadFile(file); err != nil || !bytes.Equal(current, saved) {
		t.Fatal("original request changed", err)
	}
	if status := upgradeCall(t, u, "upgrade-check", nil); status["status"] != "ready" {
		t.Fatal(status)
	}
	u.target = 3
	next := reserveTranslation(t, u)
	evidence := upgradeCall(t, u, "upgrade-sources", value.Map{"id": next["id"]})
	found := false
	for _, item := range value.List(evidence["sources"]) {
		row := value.Obj(item)
		if row["request"] == id {
			found = len(value.List(row["historical"])) == 1 && len(value.List(row["active"])) == 0
		}
	}
	if !found {
		t.Fatal("translation ancestor missing", evidence["sources"])
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, next, []any{}))
	source["ask"] = "Changed historical intent"
	if err := storage.Write(file, source); err != nil {
		t.Fatal(err)
	}
	if status := upgradeCall(t, u, "upgrade-resume", value.Map{"id": next["id"]}); status["admission"] != "stale" {
		t.Fatal(status)
	}
	if err := storage.Atomic(file, saved); err != nil {
		t.Fatal(err)
	}
	upgradeCall(t, u, "upgrade-apply", next)
}

func TestUpgradeInterruptedWriteAndReassessment(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	claim := reserveTranslation(t, u)
	id := value.String(claim["id"])
	ops := []any{value.Map{"domain": "completion", "scope": "user", "action": "set", "value": "Complete the work."}, value.Map{"domain": "pr-size", "scope": "repo", "action": "set", "value": value.Map{"added_lines_threshold": 880}}}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, ops))
	stop := errors.New("lost second receipt")
	count := 0
	err := configlayout.Upgrade(t.Context(), u.Locations, u.target, true, func(h configlayout.History) error {
		_, err := u.apply(t.Context(), h, h.Records[id], func(path string, data []byte) error {
			if err := writeDomain(path, data); err != nil {
				return err
			}
			count++
			if count == 2 {
				return stop
			}
			return nil
		})
		return err
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-cancel", "reason": "stop"})); err == nil {
		t.Fatal("cancelled partial upgrade")
	}
	if err = os.WriteFile(filepath.Join(u.Checkout, "AGENTS.md"), []byte("Changed governing instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	if status := upgradeCall(t, u, "upgrade-resume", value.Map{"id": id}); status["admission"] != "stale" {
		t.Fatal(status)
	}
	if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-apply"})); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, "retained"))
	err = configlayout.Upgrade(t.Context(), u.Locations, u.target, true, func(h configlayout.History) error {
		_, err := u.apply(t.Context(), h, h.Records[id], func(string, []byte) error { t.Fatal("repeated write"); return nil })
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	path, _ := u.domainPath("completion", "")
	if err = storage.Atomic(path, []byte("later choice")); err != nil {
		t.Fatal(err)
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	if b, _ := os.ReadFile(path); string(b) != "later choice" {
		t.Fatal("completed upgrade replayed")
	}
}

func TestUpgradeCurrentValueRequiresClarification(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	a, err := u.PrepareOptions("source", "Use 41 seconds", u.Repository, "dk-workflows:dk-ci", value.Map{"timeout_seconds": 41})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = u.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	path, _ := u.ScopePath(u.Repository)
	manual := value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 99}}}}
	if err = storage.Write(path, manual); err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	proposal := translationProposal(t, u, claim, []any{})
	if _, err = u.run(t.Context(), value.Merge(proposal, value.Map{"action": "upgrade-prepare"})); err == nil || !strings.Contains(err.Error(), "clarification required") {
		t.Fatal(err)
	}
	value.Obj(proposal["assessment"])["unresolved"] = []any{"Keep the manual timeout?"}
	if status := upgradeCall(t, u, "upgrade-prepare", proposal); status["status"] != "clarification" {
		t.Fatal(status)
	}
	if _, err = u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-apply"})); err == nil {
		t.Fatal("applied unresolved upgrade")
	}
	upgradeCall(t, u, "upgrade-clarify", value.Merge(claim, value.Map{"excerpt": "Keep the manually chosen value."}))
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{}))
	upgradeCall(t, u, "upgrade-apply", claim)
	if got, err := storage.Read(path); err != nil || !value.Equal(got, manual) {
		t.Fatal(got, err)
	}
	u.target = 3
	later := reserveTranslation(t, u)
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, later, []any{}))
	root, _ := u.Locations.Path("tasks")
	data, err := os.ReadFile(filepath.Join(root, "configuration-history", value.String(later["id"])+".json"))
	if err != nil || bytes.Contains(data, []byte("manually chosen value")) {
		t.Fatal("earlier clarification copied", err)
	}
	upgradeCall(t, u, "upgrade-apply", later)
}

func TestUpgradeObsoleteOwnedSettingsAndUpstreamGuard(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	u.Upstream = "github.com/upstream/project"
	path, _ := u.ScopePath(u.Repository)
	parent, _ := u.ScopePath(u.Upstream)
	obsolete := value.Map{"obsolete_limit": 41}
	if err := storage.Write(parent, obsolete); err != nil {
		t.Fatal(err)
	}
	if _, err := u.run(t.Context(), value.Map{"action": "upgrade-start"}); err == nil || !strings.Contains(err.Error(), "their own checkout") {
		t.Fatal(err)
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, obsolete); err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	if _, err := u.run(t.Context(), value.Merge(claim, value.Map{"action": "upgrade-prepare", "operations": []any{}})); err == nil {
		t.Fatal("unchanged obsolete workflow admitted")
	}
	target := value.Map{"extensions": value.Map{"new_limit": 41}}
	ops := []any{value.Map{"domain": "workflow", "scope": "repo", "action": "set", "value": target}}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, ops))
	upgradeCall(t, u, "upgrade-apply", claim)
	if got, err := storage.Read(path); err != nil || !value.Equal(got, target) {
		t.Fatal(got, err)
	}
}

func TestUpgradeSelectedInstructionFreshness(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	path, err := u.admissionPath(u.Repository, "instruction-sources")
	if err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"version": 1, "repository": u.Repository, "policy": value.Map{"mode": "all", "include": []any{}, "exclude": []any{"CLAUDE.md"}}}
	if err = storage.Write(path, policy); err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{}))
	for name, want := range []string{"reusable", "stale"} {
		if err = os.WriteFile(filepath.Join(u.Checkout, []string{"CLAUDE.md", "AGENTS.md"}[name]), []byte("guide"), 0600); err != nil {
			t.Fatal(err)
		}
		if status := upgradeCall(t, u, "upgrade-resume", value.Map{"id": claim["id"]}); status["admission"] != want {
			t.Fatal(status)
		}
	}
}

func TestUpgradeCompletionCommitRecovery(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	claim := reserveTranslation(t, u)
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{}))
	upgradeCall(t, u, "upgrade-apply", claim)
	root, _ := u.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	if _, err := configlayout.PrivateGit(t.Context(), dir, "reset", "--soft", "HEAD^"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.run(t.Context(), value.Map{"action": "upgrade-check"}); err == nil || !strings.Contains(err.Error(), "retry upgrade-apply") {
		t.Fatal(err)
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	if status := upgradeCall(t, u, "upgrade-check", nil); status["status"] != "ready" {
		t.Fatal(status)
	}
}
