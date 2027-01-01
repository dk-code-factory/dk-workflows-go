package tasks

import (
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAlternativeDescriptorCompatibility(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	old := "dk-workflows:dk-architecture-review"
	current := "dk-workflows:dk-alternatives-review"
	user := filepath.Join(t.TempDir(), "runtime/architecture.py")
	item := value.Map{"kind": "architecture", "skill": reviewOwner, "options": value.Map{"architecture": value.Map{"review_skill": old}, "permissions": value.Map{"edit_architecture_decisions": true}}, "definition": value.Map{
		"skill_identity": old, "assigned_instructions": old,
		"resources": value.Map{"architecture_guidance": filepath.Join(root, "docs/architecture-review.md"), "architecture_custom": user},
		"inputs":    value.Map{"architecture_governing_a": user, "architecture_current_pr": "pr.json"},
		"options":   value.Map{"architecture_verification": old},
	}}
	before := value.MustDigest(item)
	out, err := CompatibleDescriptor(item, root)
	d := value.Obj(out["definition"])
	opts := value.Obj(out["options"])
	if err != nil || out["kind"] != "alternatives" || value.Obj(opts["alternatives"])["review_skill"] != current || value.Obj(opts["permissions"])["edit_alternatives_decisions"] != true || d["skill_identity"] != current || d["assigned_instructions"] != old || value.Obj(d["options"])["alternatives_verification"] != old || value.Obj(d["inputs"])["alternatives_governing_a"] != user || value.Obj(d["inputs"])["alternatives_current_pr"] != "pr.json" || value.Obj(d["resources"])["architecture_custom"] != user || value.Obj(d["resources"])["alternatives_guidance"] != filepath.Join(root, "docs/alternatives-review.md") || before != value.MustDigest(item) {
		t.Fatal(out, err)
	}
	if Key(nil, "architecture-comparison-review", old, nil) != Key(nil, "alternatives-comparison-review", current, nil) {
		t.Fatal("key changed")
	}
	for owner, provider := range map[string]string{fixOwner: "dk-workflows:dk-issue-alternatives", reviewOwner: "dk-workflows:dk-pr-alternatives"} {
		entry := value.Map{"kind": "assessed-alternatives", "stage": "assessment", "skill": owner, "definition": value.Map{"skill_identity": "dk-workflows:dk-pr-assessment", "instructions": value.Map{"prompt": filepath.Join(root, "codex/skills/dk-pr-assessment/SKILL.md")}}}
		converted, err := CompatibleDescriptor(entry, root)
		def := value.Obj(converted["definition"])
		if err != nil || def["skill_identity"] != provider || value.Obj(def["instructions"])["prompt"] != filepath.Join(root, "runtime/pr_assessment.py") {
			t.Fatal(converted, err)
		}
	}
	value.Obj(value.Obj(item["definition"])["inputs"])["alternatives_current_pr"] = "other"
	if _, err := CompatibleDescriptor(item, root); err == nil {
		t.Fatal("conflicting inputs accepted")
	}
}

func TestSavedAlternativeLabels(t *testing.T) {
	t.Parallel()
	ctx, s, item, path := taskDefinitionFixture(t)
	d := value.Obj(item["definition"])
	d["inputs"] = value.Map{"architecture_current_pr": path}
	prepared, err := s.PrepareTasks(ctx, value.Map{"tasks": []any{item}, "run": "run", "cycle": "one"})
	if err != nil {
		t.Fatal(err)
	}
	key := value.String(value.Obj(value.List(prepared["tasks"])[0])["key"])
	before, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.SavedTaskSpec(ctx, key)
	if err != nil || value.Obj(saved["inputs"])["alternatives_current_pr"] != path {
		t.Fatal(saved, err)
	}
	after, err := s.Read()
	if err != nil || !value.Equal(before, after) {
		t.Fatal("read rewrote history", err)
	}
}
