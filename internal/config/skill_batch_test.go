package config

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSkillDomainBatch(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := t.Context()
	const repo, skill = "github.com/o/r", "dk-workflows:dk-ci"
	path, _ := l.ScopePath(repo)
	entry := value.Map{"options": value.Map{"timeout_seconds": 90, "poll_interval_seconds": 4}, "behavior": value.Map{"default": value.Map{"override": "original", "append": "extra"}}}
	saved := value.Map{"extensions": value.Map{"opaque": "unrelated private text"}, "skill_defaults": value.Map{skill: entry}}
	if err := storage.Write(path, saved); err != nil {
		t.Fatal(err)
	}
	options := value.Map{"domain": "skill", "action": "set", "scope": "repo", "skill": skill, "value": value.Map{"timeout_seconds": 80}}
	behavior := value.Map{"domain": "behavior", "action": "set", "scope": "repo", "skill": skill, "role": "default", "value": value.Map{"append": "new"}}
	for _, ops := range [][]any{{options, behavior}, {options, value.Map{"domain": "workflow", "scope": "repo", "action": "reset"}}, {value.Merge(options, value.Map{"path": "file"})}, {value.Merge(options, value.Map{"skill": "other:skill"})}, {value.Merge(behavior, value.Map{"role": "unknown"})}, {value.Merge(behavior, value.Map{"action": "reset"})}} {
		if _, err := l.PrepareBatch("bad", "change settings", repo, "", ops); err == nil {
			t.Fatal(ops)
		}
	}
	apply := func(id string, ops ...any) value.Map {
		t.Helper()
		a, err := l.PrepareBatch(id, "change settings", repo, "", ops)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := l.ReviewContext(a, repo, "")
		if err != nil || len(value.List(preview["decisions"])) == 0 {
			t.Fatal(preview, err)
		}
		for range 2 {
			if _, err = l.Admit(ctx, a); err != nil {
				t.Fatal(err)
			}
		}
		row, err := l.AdmissionHistory(repo, "settings", a.ID)
		raw, _ := value.Canonical(row)
		if err != nil || strings.Contains(string(raw), "unrelated private text") {
			t.Fatal("history", err)
		}
		current, err := storage.Read(path)
		if err != nil || !value.Equal(current["extensions"], saved["extensions"]) {
			t.Fatal(current, err)
		}
		return value.Obj(value.Obj(current["skill_defaults"])[skill])
	}
	got := apply("set", options, value.Map{"domain": "completion", "scope": "user", "action": "set", "value": "finish"})
	if !value.Equal(got["options"], options["value"]) || !value.Equal(got["behavior"], entry["behavior"]) {
		t.Fatal(got)
	}
	got = apply("behavior", behavior)
	if !value.Equal(value.Obj(got["behavior"])["default"], value.Map{"override": "original", "append": "new"}) {
		t.Fatal(got)
	}
	delete(options, "value")
	options["action"] = "reset"
	got = apply("remove", options)
	if got["options"] != nil || got["behavior"] == nil {
		t.Fatal(got)
	}
	delete(behavior, "value")
	behavior["action"] = "reset"
	if got = apply("clear", behavior); got != nil {
		t.Fatal(got)
	}
	if next, err := projectSkillDomain(behavior, nil); err != nil || next != nil {
		t.Fatal(next, err)
	}
}

func TestSkillDomainUpgrade(t *testing.T) {
	t.Parallel()
	u := upgradeFixture(t)
	claim := reserveTranslation(t, u)
	const skill = "dk-workflows:dk-ci"
	ops := []any{
		value.Map{"domain": "skill", "skill": skill, "scope": "user", "action": "set", "value": value.Map{"timeout_seconds": 61}},
		value.Map{"domain": "behavior", "skill": skill, "role": "default", "scope": "repo", "action": "set", "value": value.Map{"append": "Review exact attempts."}},
	}
	upgradeCall(t, u, "upgrade-prepare", translationProposal(t, u, claim, ops))
	for range 2 {
		upgradeCall(t, u, "upgrade-apply", claim)
	}
	for _, owner := range []string{"", u.Repository} {
		path, _ := u.ScopePath(owner)
		raw, err := storage.Read(path)
		got := value.Obj(value.Obj(raw["skill_defaults"])[skill])
		if err != nil {
			t.Fatal(err)
		}
		if owner == "" {
			if !value.Equal(got["options"], value.Obj(ops[0])["value"]) {
				t.Fatal(got)
			}
		} else if !value.Equal(value.Obj(got["behavior"])["default"], value.Obj(ops[1])["value"]) {
			t.Fatal(got)
		}
	}
}

func TestSkillDomainAlias(t *testing.T) {
	t.Parallel()
	const legacy = "dk-workflows:dk-architecture-review"
	const current = "dk-workflows:dk-alternatives-review"
	initial := value.Map{"skill_defaults": value.Map{legacy: value.Map{"options": value.Map{}}}}
	raw, _ := value.Canonical(initial)
	op := value.Map{"domain": "behavior", "scope": "user", "skill": current, "action": "set", "role": "default", "value": value.Map{"append": "Use both names."}}
	next, err := projectSkillDomain(op, raw)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := value.Object(next)
	defaults := value.Obj(result["skill_defaults"])
	if defaults[current] != nil || value.Obj(defaults[legacy])["behavior"] == nil {
		t.Fatal(result)
	}
}
