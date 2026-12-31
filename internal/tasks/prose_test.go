package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestProseHandoff(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	commit := func(body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "guide"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", "guide")
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "revision", "--no-gpg-sign", "--allow-empty")
		return git("rev-parse", "HEAD")
	}
	base := commit("base\n")
	head := commit("first\n")
	d := value.Obj(item["definition"])
	source := value.Map{"checkout": dir, "base": base, "target": base, "head": head}
	d["git"] = source
	plan, err := s.ProseHandoff(ctx, item, "", "")
	if err != nil || plan["mode"] != "full" || !strings.Contains(value.String(plan["patch"]), "+first") {
		t.Fatal(plan, err)
	}
	request := value.Obj(plan["request"])
	request["run"] = "prose"
	request["cycle"] = "one"
	batch, err := s.PrepareTasks(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(batch["tasks"])[0])
	key := value.String(row["key"])
	pending, err := s.ProseHandoff(ctx, nil, key, head)
	if err != nil || pending["action"] != "recover_required" {
		t.Fatal(pending, err)
	}
	capture, err := CaptureSpec(ctx, value.Obj(row["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	report["changed_locations"] = []any{"guide"}
	report["validation"] = []any{"reviewed diff"}
	report["unresolved_ambiguities"] = []any{}
	report["reference_verification_limits"] = []any{}
	pins := value.Map{"head": head, "baseline": base, "output": base}
	report["prose_cleanup"] = pins
	finish := func() error {
		_, err := s.Finish(ctx, capture, value.String(value.Obj(row["claim"])["id"]), []byte("primary"), report, "complete")
		return err
	}
	if err := finish(); err == nil {
		t.Fatal("accepted wrong output tree")
	}
	pins["output"] = head
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	same := commit("first\n")
	reuse, err := s.ProseHandoff(ctx, nil, key, same)
	if err != nil || reuse["action"] != "reuse" || reuse["output"] != head {
		t.Fatal(reuse, err)
	}
	next := commit("second\n")
	delta, err := s.ProseHandoff(ctx, nil, key, next)
	if err != nil || delta["mode"] != "delta" || delta["baseline"] != head || !strings.Contains(value.String(delta["patch"]), "-first") {
		t.Fatal(delta, err)
	}
	saved := value.Obj(value.Obj(value.List(value.Obj(delta["request"])["tasks"])[0])["definition"])
	if value.Obj(saved["git"])["base"] != base || !value.Text(value.Obj(saved["inputs"])["prose_previous"]) {
		t.Fatal(saved)
	}
	source["head"] = next
	d["assigned_instructions"] = "Changed guidance"
	fresh, err := s.ProseHandoff(ctx, item, "", "")
	if err != nil || fresh["mode"] != "full" || fresh["baseline"] != base {
		t.Fatal(fresh, err)
	}
	source["head"] = "HEAD"
	if _, err := s.ProseHandoff(ctx, item, "", ""); err == nil {
		t.Fatal("accepted mutable ref")
	}
}

func TestProseFinalizerSelection(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows:dk-asd-ste100", "dk-workflows:dk-plain-english", "example:inspect"} {
		t.Run(skill, func(t *testing.T) {
			t.Parallel()
			ctx, s, item, _ := taskDefinitionFixture(t)
			dir := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				out, err := Git(ctx, dir, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out))
			}
			git("init", "-q")
			git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "base", "--no-gpg-sign", "--allow-empty")
			head := git("rev-parse", "HEAD")
			item["kind"], item["skill"], item["selection"], item["index"], item["run"] = "skill", "dk-workflows:dk-pr-fix", "finalizers", 0, "run"
			item["options"] = value.Map{"alternatives": value.Map{"enabled": false}, "finalizers": []any{value.Map{"skill": skill, "instructions": "Preserve terminology."}}}
			d := value.Obj(item["definition"])
			d["skill_identity"] = skill
			d["git"] = value.Map{"checkout": dir, "base": head, "head": head, "target": head}
			plan, err := s.ProseHandoff(ctx, item, "", "")
			if err != nil || plan["patch"] != "" {
				t.Fatal(plan, err)
			}
			prepared, err := s.PrepareTasks(ctx, value.Obj(plan["request"]))
			if err != nil {
				t.Fatal(err)
			}
			assignment := value.Obj(value.Obj(value.List(prepared["tasks"])[0])["assignment"])
			if value.Obj(assignment["skill"])["identity"] != skill || !strings.Contains(value.String(value.Obj(assignment["task"])["instructions"]), "Preserve terminology.") || value.Obj(proseOptions(assignment)["prose_cleanup"])["head"] != head {
				t.Fatal(assignment)
			}
		})
	}
}
