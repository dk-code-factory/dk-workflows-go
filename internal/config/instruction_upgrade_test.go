package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInstructionSourceBatch(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	policy := value.Map{"mode": "custom", "include": []any{"CONTRIBUTING.md", "AGENTS.md"}, "exclude": []any{"CLAUDE.md"}}
	op := value.Map{"domain": "instruction-sources", "scope": "repo", "action": "set", "value": policy}
	for _, change := range []value.Map{{"scope": "user"}, {"value": nil}, {"value": value.Merge(policy, value.Map{"include": []any{"../escape"}})}, {"value": value.Merge(policy, value.Map{"exclude": []any{"AGENTS.md"}})}} {
		if _, err := l.PrepareBatch("invalid", "Set source policy", repo, "", []any{value.Merge(op, change)}); err == nil {
			t.Fatal(change)
		}
	}
	apply := func(operation value.Map) {
		t.Helper()
		a, err := l.PrepareBatch(value.String(operation["action"]), "Set source policy", repo, "", []any{operation})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	apply(op)
	snapshot, err := l.DomainSnapshot([]string{"instruction-sources"}, repo, "github.com/u/r")
	if err != nil {
		t.Fatal(err)
	}
	layers := value.Obj(snapshot["instruction-sources"])
	raw := value.Obj(value.Obj(layers["repo"])["value"])
	if len(layers) != 1 || !value.Equal(value.Obj(raw["policy"])["include"], []any{"AGENTS.md", "CONTRIBUTING.md"}) {
		t.Fatal(layers)
	}
	apply(value.Map{"domain": "instruction-sources", "scope": "repo", "action": "reset"})
	path, _ := l.admissionPath(repo, "instruction-sources")
	got, err := storage.Read(path)
	if err != nil || !value.Equal(got, value.Map{"version": 1, "repository": repo, "policy": nil}) {
		t.Fatal(got, err)
	}
}

func TestUpgradeInstructionPolicyRecovery(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	selected := filepath.Join(u.Checkout, "CONTRIBUTING.md")
	excluded := filepath.Join(u.Checkout, "CLAUDE.md")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(selected, "Selected")
	write(excluded, "Excluded")
	claim := reserveTranslation(t, u)
	id := value.String(claim["id"])
	ref := value.Map{"id": id}
	policy := value.Map{"mode": "custom", "include": []any{"CONTRIBUTING.md"}, "exclude": []any{}}
	ops := []any{value.Map{"domain": "instruction-sources", "scope": "repo", "action": "set", "value": policy}, value.Map{"domain": "completion", "scope": "user", "action": "set", "value": "Finish."}}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, ops))
	write(selected, "Edited")
	if got := upgradeCall(t, u, "upgrade-resume", ref); got["admission"] != "stale" {
		t.Fatal(got)
	}
	write(selected, "Selected")
	write(excluded, "Unrelated")
	if got := upgradeCall(t, u, "upgrade-resume", ref); got["admission"] != "reusable" {
		t.Fatal(got)
	}
	stop := errors.New("interrupted after policy")
	sourcePath, _ := u.admissionPath(u.Repository, "instruction-sources")
	err := configlayout.Upgrade(t.Context(), u.Locations, u.target, true, func(h configlayout.History) error {
		_, err := u.apply(t.Context(), h, h.Records[id], func(path string, data []byte) error {
			if path != sourcePath {
				return stop
			}
			return writeDomain(path, data)
		})
		return err
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if _, err = u.InspectSetup(t.Context(), u.Checkout, u.Repository, "", nil); err == nil {
		t.Fatal("read partial policy")
	}
	if got := upgradeCall(t, u, "upgrade-resume", ref); got["admission"] != "reusable" {
		t.Fatal(got)
	}
	upgradeCall(t, u, "upgrade-apply", claim)
	saved, err := storage.Read(sourcePath)
	if err != nil || !value.Equal(saved["policy"], policy) {
		t.Fatal(saved, err)
	}
	u.target++
	later := reserveTranslation(t, u)
	proposal := translationProposal(t, u, later, []any{})
	upgradeCall(t, u, "upgrade-prepare", proposal)
	upgradeCall(t, u, "upgrade-apply", later)
}

func TestInstructionProposalFreshness(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := loader(t)
	const repo = "github.com/o/r"
	op := value.Map{"domain": "instruction-sources", "scope": "repo", "action": "set", "value": value.Map{"mode": "custom", "include": []any{"selected.md"}, "exclude": []any{}}}
	prepare := func() (Admission, error) {
		return l.PrepareCheckoutBatch(t.Context(), dir, "choose", "Select just selected.md", repo, "", "", []any{op})
	}
	if _, err := prepare(); err == nil {
		t.Fatal("missing selection accepted")
	}
	path := filepath.Join(dir, "selected.md")
	if err := os.WriteFile(path, []byte("Original"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("Unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = l.CheckAdmissionContext(a, repo, "", dir); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("Changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = l.CheckAdmissionContext(a, repo, "", dir); err == nil {
		t.Fatal("accepted stale selection")
	}
}

func TestUpgradeRetainsPriorInstructionDecision(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	policy := value.Map{"version": 1, "repository": u.Repository, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{}}}
	a := testAdmission("existing-selection", u.Repository, value.Map{}, policy)
	a.Domain = "instruction-sources"
	if _, err := u.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	claim := reserveTranslation(t, u)
	proposal := translationProposal(t, u, claim, []any{})
	if len(value.List(proposal["lineage"])) == 0 {
		t.Fatal("omitted prior selection")
	}
	upgradeCall(t, u, "upgrade-prepare", proposal)
	upgradeCall(t, u, "upgrade-apply", claim)
}
