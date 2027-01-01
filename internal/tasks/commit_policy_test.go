package tasks

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitPolicyHandoff(t *testing.T) {
	t.Parallel()
	ctx, dir := t.Context(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "--allow-empty", "-qm", "base")
	base := git("rev-parse", "HEAD")
	git("commit", "--allow-empty", "-qm", "feature")
	head := git("rev-parse", "HEAD")
	p := CommitPolicy{Loader: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Directory: dir, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/8"}
	write := func(name, body string) {
		t.Helper()
		if err := storage.Atomic(filepath.Join(dir, name), []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	write("skill.txt", "first")
	d := value.Map{"skill_identity": policyOwner, "assigned_instructions": "Review the series.", "resources": value.Map{"skill": "skill.txt"}, "git": value.Map{"checkout": ".", "base": base, "target": base, "head": head, "history": true, "head_sensitive": true}, "governing_inputs_complete": true}
	spec := func() value.Map {
		t.Helper()
		s, err := p.Spec(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return value.Clone(s).(value.Map)
	}
	round := func(s, report value.Map, prompt any) value.Map {
		t.Helper()
		h, err := p.Handoff(ctx, s, report)
		if err != nil || h["policy_prompt"] != prompt {
			t.Fatal(err, h["policy_prompt"])
		}
		h = value.Clone(h).(value.Map)
		if _, err := p.Verify(ctx, d, h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	s := spec()
	round(s, nil, nil)
	if _, err := p.Handoff(ctx, s, value.Map{}); err == nil {
		t.Fatal("default consumed report")
	}
	p.Options = value.Map{"policy": value.Map{"prompt": "Keep commits small."}}
	if _, err := p.Handoff(ctx, s, nil); err == nil {
		t.Fatal("ignored changed options")
	}
	s = spec()
	h := round(s, nil, "Keep commits small.")
	p.Options = nil
	if _, err := p.Handoff(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Verify(ctx, d, h); err == nil {
		t.Fatal("verified without original options")
	}
	p.Options = value.Map{"policy": value.Map{"skill": "dk-workflows:dk-plain-english", "instructions": "Check language."}}
	if _, err := p.Spec(ctx, d); err == nil {
		t.Fatal("wrong provider")
	}
	d["skill_identity"] = "dk-workflows:dk-plain-english"
	s = spec()
	report := value.Map{"complete": true, "findings": []any{}, "policy_prompt": "Explain intent."}
	h = round(s, report, "Explain intent.")
	store, err := New(p.Loader.Locations, p.Repository, p.PR, dir)
	if err != nil {
		t.Fatal(err)
	}
	capture := func() Capture {
		t.Helper()
		captured, err := CaptureSpec(WithTaskPolicy(ctx, p.Loader, dir), spec())
		if err != nil {
			t.Fatal(err)
		}
		return captured
	}
	captured := capture()
	start, err := store.Start(ctx, captured, StartOptions{})
	if err != nil || start["action"] != "invoke" {
		t.Fatal(start, err)
	}
	data, err := value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(ctx, captured, value.String(value.Obj(start["claim"])["id"]), data, report, "complete"); err != nil {
		t.Fatal(err)
	}
	policies, err := p.Loader.Locations.Path("policies")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(filepath.Join(policies, "drafting.json"), value.Map{"issue_description": "other:issue"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(p.Loader.Locations, p.Repository, p.PR, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.Start(ctx, capture(), StartOptions{}); err != nil || got["action"] != "reuse" {
		t.Fatal(got, err)
	}
	if _, err := p.Verify(ctx, d, h); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []value.Map{nil, {"complete": false}, {"findings": nil}, {"blockers": []any{"blocked"}}, {"policy_prompt": "bad\x00text"}} {
		var r value.Map
		if bad != nil {
			r = value.Merge(report, bad)
		}
		if _, err := p.Handoff(ctx, s, r); err == nil {
			t.Fatal("accepted report", r)
		}
	}
	h["policy_prompt"] = "other"
	if _, err := p.Verify(ctx, d, h); err == nil {
		t.Fatal("altered handoff")
	}
	h["policy_prompt"] = "Explain intent."
	write("skill.txt", "changed")
	if _, err := p.Handoff(ctx, s, report); err == nil {
		t.Fatal("resource drift")
	}
	if _, err := p.Verify(ctx, d, h); err == nil {
		t.Fatal("verified stale assignment")
	}
	write("skill.txt", "first")
	for _, provider := range []any{"team:policy", value.Map{"skill": "team:policy", "instructions": "Return guidance.", "options": value.Map{"style": "short"}, "agent": value.Map{"model": "chosen", "reasoning_effort": "high"}}, value.Map{"instructions": "Use logical groups.", "agent": value.Map{}}} {
		d["skill_identity"] = "team:policy"
		if obj := value.Obj(provider); obj != nil && obj["skill"] == nil {
			d["skill_identity"] = policyOwner
		}
		p.Options = value.Map{"policy": provider}
		s = spec()
		round(s, report, "Explain intent.")
		if extra := value.String(value.Obj(provider)["instructions"]); extra != "" && !strings.HasSuffix(value.String(value.Obj(s["task"])["instructions"]), extra) {
			t.Fatal("lost configured instructions")
		}
	}
	p.Options = nil
	d["skill_identity"] = policyOwner
	path, err := p.Loader.ScopePath(p.Repository)
	if err != nil {
		t.Fatal(err)
	}
	save := func(prompt string) {
		t.Helper()
		if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{policyOwner: value.Map{"options": value.Map{"policy": value.Map{"prompt": prompt}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	save("Scoped.")
	s = spec()
	h = round(s, nil, "Scoped.")
	if value.Obj(h["configuration"])["file"] != path {
		t.Fatal(h["configuration"])
	}
	wrong := p
	wrong.PR = "https://github.com/o/r/pull/9"
	if _, err := wrong.Handoff(ctx, s, nil); err == nil {
		t.Fatal("cross-PR handoff")
	}
	save("Changed.")
	if _, err := p.Verify(ctx, d, h); err == nil {
		t.Fatal("policy drift")
	}
	save("Scoped.")
	if _, err := p.Verify(ctx, d, h); err != nil {
		t.Fatal(err)
	}
	write("AGENTS.md", "new guidance")
	if _, err := p.Verify(ctx, d, h); err == nil {
		t.Fatal("guidance drift")
	}
	value.Obj(d["git"])["head"] = "HEAD"
	if _, err := p.Spec(ctx, d); err == nil {
		t.Fatal("accepted movable pin")
	}
}
