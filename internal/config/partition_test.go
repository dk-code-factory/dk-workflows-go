package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPartitionScopeAndHistory(t *testing.T) {
	t.Parallel()
	const repo = "github.com/o/r"
	const pr = "https://github.com/o/r/pull/4"
	const other = "https://github.com/o/r/pull/5"
	l := loader(t)
	file, err := l.domainPath("pr-partition", pr)
	if err != nil {
		t.Fatal(err)
	}
	decline := value.Map{"behavior": "split_related", "action_id": "earlier", "reason": "Prior decline.", "source": "user"}
	decline["id"] = value.MustDigest(decline)
	original := value.Map{"schema_version": 1, "pr_url": pr, "history": []any{}, "declines": []any{decline}}
	if err = storage.Write(file, original); err != nil {
		t.Fatal(err)
	}
	op := value.Map{"scope": "pr", "domain": "pr-partition", "action": "disable", "reason": "Original decision."}
	if _, err = l.PrepareBatch("missing", "Disable", repo, "", []any{op}); err == nil {
		t.Fatal("missing PR")
	}
	apply := func(key string, operation value.Map) {
		t.Helper()
		a, err := l.PrepareBatchForPR(key, "Change partition settings", repo, "", pr, []any{operation})
		if err != nil {
			t.Fatal(err)
		}
		if err = l.CheckAdmissionForPR(a, repo, "", t.TempDir(), other); err == nil {
			t.Fatal("approval transferable to another PR")
		}
		if _, err = l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	apply("first", op)
	set := value.Merge(op, value.Map{"action": "instructions", "instructions": "Keep the migration together.\n", "reason": "Scope requested."})
	apply("second", set)
	apply("third", set)
	saved, err := storage.Read(file)
	if err != nil || !value.Equal(saved["declines"], original["declines"]) || len(value.List(saved["history"])) != 2 || !value.Equal(partitionPolicy(saved), value.Map{"enabled": true, "instructions": set["instructions"]}) {
		t.Fatal(saved, err)
	}
	for _, url := range []string{pr, other} {
		draft, err := l.PrepareBatchForPR("preview", "Review policy", repo, "", url, []any{op})
		if err != nil {
			t.Fatal(err)
		}
		review, err := l.ReviewContext(draft, repo, "")
		if err != nil || (len(value.List(review["candidates"])) > 0) != (url == pr) {
			t.Fatal(url, review, err)
		}
	}
	value.Obj(value.List(saved["history"])[0])["reason"] = "Rewritten"
	if err = storage.Write(file, saved); err != nil {
		t.Fatal(err)
	}
	if _, err = l.DomainSnapshotForPR([]string{"pr-partition"}, repo, "", pr); err == nil {
		t.Fatal("altered history accepted")
	}
}

func TestPartitionInvalidTargets(t *testing.T) {
	t.Parallel()
	l := loader(t)
	for _, pr := range []string{"https://github.com/../r/pull/4", "https://github.com/o/r/pull/0", "https://github.com/o/r/pull/1?query", "https://github.com/o/another/pull/1", "http://github.com/o/r/pull/1"} {
		if _, err := l.DomainSnapshotForPR([]string{"pr-partition"}, "github.com/o/r", "", pr); err == nil {
			t.Fatal(pr)
		}
	}
}

func TestPartitionUpgrade(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	u.PR = "https://github.com/o/r/pull/4"
	u.HeadRepository = u.Repository
	claim := reserveTranslation(t, u)
	op := value.Map{"scope": "pr", "domain": "pr-partition", "action": "disable", "reason": "Original decision."}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, []any{op}))
	upgradeCall(t, u, "upgrade-apply", claim)
	u.target++
	claim = reserveTranslation(t, u)
	proposal := translationProposal(t, u, claim, []any{})
	if len(value.List(proposal["lineage"])) == 0 {
		t.Fatal(proposal)
	}
	upgradeCall(t, u, "upgrade-prepare", proposal)
	upgradeCall(t, u, "upgrade-apply", claim)
}

func TestPartitionRead(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	l := loader(t)
	initial, err := l.Partition("github.com/o/r", "", pr)
	if err != nil || value.Obj(initial["policy"])["enabled"] != true {
		t.Fatal(initial, err)
	}
	if _, err := l.Partition("github.com/o/x", "", pr); err == nil {
		t.Fatal("unrelated PR")
	}
	file, err := l.domainPath("pr-partition", pr)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := partitionDecision(nil, "disable", "same feature", "user", nil)
	if err != nil {
		t.Fatal(err)
	}
	saved := value.Map{"schema_version": 1, "pr_url": pr, "history": []any{decision}, "declines": []any{}}
	if err := storage.Write(file, saved); err != nil {
		t.Fatal(err)
	}
	current, err := l.Partition("github.com/o/r", "", pr)
	if err != nil || value.Obj(current["policy"])["enabled"] != false || current["revision"] == initial["revision"] {
		t.Fatal(current, err)
	}
	decision["reason"] = "changed"
	if err := storage.Write(file, saved); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Partition("github.com/o/r", "", pr); err == nil {
		t.Fatal("changed history")
	}
}

func TestPartitionDecline(t *testing.T) {
	t.Parallel()
	const repo = "github.com/o/r"
	const pr = "https://github.com/o/r/pull/2"
	l := loader(t)
	op := value.Map{"scope": "pr", "domain": "pr-partition", "action": "decline", "action_id": "concrete", "behavior": "split_related", "reason": "Keep these changes together", "source": "user"}
	for _, key := range []string{"first", "second"} {
		admission, err := l.PrepareBatchForPR(key, "Decline one proposal", repo, "", pr, []any{op})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Admit(t.Context(), admission); err != nil {
			t.Fatal(err)
		}
	}
	current, err := l.Partition(repo, "", pr)
	if err != nil || len(value.List(current["declines"])) != 1 || value.Obj(current["policy"])["enabled"] != true {
		t.Fatal(current, err)
	}
	delete(op, "source")
	if _, err := l.PrepareBatchForPR("missing", "Missing source", repo, "", pr, []any{op}); err == nil {
		t.Fatal("unsourced decline accepted")
	}
}

func TestPartitionBinding(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	const pr = "https://github.com/o/r/pull/7"
	apply := func(action string, fields value.Map) value.Map {
		t.Helper()
		op := value.Merge(value.Map{"domain": "pr-partition", "scope": "pr", "action": action}, fields)
		a, err := l.PrepareBatchForPR("test-"+action, "Set partition preference", repo, "", pr, []any{op})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		report, err := l.Partition(repo, "", "https://github.com/O/R/pull/7/")
		if err != nil || report["pr_url"] != pr {
			t.Fatal(report, err)
		}
		return report
	}
	set := apply("instructions", value.Map{"instructions": "Keep the tests with the implementation."})
	origin := value.Obj(set["instructions_source"])
	if origin["source"] != set["instructions"] || origin["id"] != value.Obj(set["decision"])["id"] {
		t.Fatal(set)
	}
	off := apply("disable", value.Map{"reason": "Postpone"})
	on := apply("enable", value.Map{"reason": "Resume"})
	if on["fingerprint"] == off["fingerprint"] || on["fingerprint"] == set["fingerprint"] || !value.Equal(on["instructions_source"], origin) {
		t.Fatal(on)
	}
	declined := apply("decline", value.Map{"reason": "Keep this change", "source": "operator", "behavior": "split_related", "action_id": "candidate"})
	if declined["fingerprint"] != on["fingerprint"] || declined["revision"] == on["revision"] {
		t.Fatal(declined)
	}
	cleared := apply("clear-instructions", value.Map{"reason": "No conditions"})
	if cleared["instructions"] != nil || value.Obj(cleared["instructions_source"]) != nil || len(value.List(cleared["declines"])) != 1 {
		t.Fatal(cleared)
	}
}
