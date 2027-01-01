package tasks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPinnedTaskKeys(t *testing.T) {
	t.Parallel()
	repo, pr := "github.com/org/repo", "https://github.com/org/repo/pull/7"
	subject, err := Identity("remote:GitHub.com/Org/Repo.git", "https://GitHub.com/Org/Repo/pull/007/")
	if err != nil || !value.Equal(subject, value.Map{"repository": repo, "pr": pr}) {
		t.Fatal(subject, err)
	}
	for _, bad := range []string{"http://github.com/org/repo/pull/7", "https://github.com/org/repo/pull/+7", "https://github.com/org/repo/pull/%37", pr + "?q=1", pr + "#ref", "https://other@github.com/org/repo/pull/7", "https://github.com/org/other/pull/7"} {
		if _, err = Identity(repo, bad); err == nil {
			t.Fatal(bad)
		}
	}
	key := func(task, skill string) string {
		return value.MustDigest(value.Map{"repository": repo, "pr": pr, "task": task, "skill": skill})
	}
	for _, stage := range []string{"assessment", "comparison", "impact", "selection", "alignment", "verification"} {
		task := "alternatives-" + stage + "-review"
		original := "architecture-" + stage + "-review"
		for old, alias := range map[string]string{"dk-architecture-review": "dk-alternatives-review", "dk-pr-review-architect": "dk-pr-review-alternatives", "dk-issue-implementation-alternatives": "dk-issue-alternatives"} {
			for _, name := range []string{old, alias} {
				if Key(subject, task, "dk-workflows:"+name, nil) != key(original, "dk-workflows:"+old) {
					t.Fatal(task, name)
				}
			}
		}
		if Key(subject, task, "team:review", nil) != key(task, "team:review") || Key(subject, task, "team:review", value.Map{"alternatives": value.Map{"stage": stage}}) != key(original, "team:review") {
			t.Fatal(stage)
		}
		if Key(subject, task, "team:review", value.Map{"alternatives": value.Map{"owner": "dk-workflows:dk-pr-fix"}}) != key(task, "dk-workflows:dk-pr-fix") {
			t.Fatal(stage)
		}
	}
	for _, skill := range []string{"dk-pr-assessment", "dk-pr-alternatives", "dk-issue-alternatives", "dk-issue-implementation-alternatives"} {
		if Key(subject, "pr-purpose-assessment", "dk-workflows:"+skill, nil) != key("pr-purpose-assessment", "dk-workflows:dk-pr-assessment") {
			t.Fatal(skill)
		}
	}
}
func TestOriginalEnvelopeContract(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	m, err := storage.Read("testdata/result.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "results", "original.json")
	ref := value.Map{"file": "original.json", "hash": value.MustDigest(m), "fingerprint": m["fingerprint"]}
	entry := value.Map{"key": m["key"], "result": ref}
	if err = storage.Write(path, m); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Saved(entry); err != nil {
		t.Fatal(err)
	}
	for k, v := range (value.Map{"contract": "2", "key": "changed", "fingerprint": "foreign", "original": value.String(m["original"]) + "\n", "original_sha256": "changed", "status": "failed", "normalized": value.Map{"complete": 1}}) {
		forged := value.Merge(m, value.Map{k: v})
		ref["hash"] = value.MustDigest(forged)
		if err = storage.Write(path, forged); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Saved(entry); err == nil {
			t.Fatal(k)
		}
	}
	if err = storage.Write(path, m); err != nil {
		t.Fatal(err)
	}
	ref["hash"] = value.MustDigest(m)
	if err = os.Symlink(path, filepath.Join(s.Root, "results", "alias.json")); err != nil {
		t.Fatal(err)
	}
	ref["file"] = "alias.json"
	if _, err = s.Saved(entry); err == nil {
		t.Fatal("result alias accepted")
	}
}
