package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestProseFinalizerPatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		raw, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q")
	commit := func() string {
		git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "change")
		return git("rev-parse", "HEAD")
	}
	base := commit()
	for _, file := range []string{"guide.md", "other.md"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("added "+file+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	head := commit()
	r := Runtime{PR: "https://github.com/o/r/pull/1", Directory: dir}
	pin := github.Pull{URL: r.PR, Base: base, Head: head, BaseTip: base}
	paths := []string{"guide.md"}
	w := SDKWorker{Provider: agents.Claude, Directory: dir, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
	for _, skill := range []string{"dk-workflows:dk-plain-english", "dk-workflows:dk-asd-ste100"} {
		child := Request{ID: "cleanup", Invocation: config.Invocation{Skill: skill, Instructions: "Keep names."}, Inputs: value.Map{}, Binding: &StageBinding{Paths: &paths}}
		if err := r.bindProseFinalizer(ctx, &child, pin); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(child.Invocation.Instructions, "Keep names.") || strings.Contains(child.Invocation.Instructions, "dictionary") != strings.HasSuffix(skill, "ste100") {
			t.Fatal(child.Invocation.Instructions)
		}
		_, payload, err := w.Prepare(ctx, child)
		if err != nil || !strings.Contains(payload, "+added guide.md") || strings.Contains(payload, "other.md") {
			t.Fatal(err, payload)
		}
		saved, _ := value.Canonical(child.Inputs)
		if strings.Contains(string(saved), "added guide.md") {
			t.Fatal("candidate patch copied into managed inputs")
		}
		report := value.Map{"prose_cleanup": value.Map{"baseline": base, "head": head, "output": head}, "validation": []any{"Reviewed added line"}, "changed_locations": []any{}, "reference_verification_limits": []any{"No dictionary access"}, "unresolved_ambiguities": []any{}}
		if err := child.Validate(report); err != nil {
			t.Fatal(err)
		}
		delete(report, "reference_verification_limits")
		if err := child.Validate(report); err == nil {
			t.Fatal("missing limitations field")
		}
		*child.prosePatch = "substitution"
		if _, _, err := w.Prepare(ctx, child); err == nil {
			t.Fatal("substituted patch accepted")
		}
	}
	empty := []string{}
	if patch, err := tasks.ScopedProsePatch(ctx, dir, base, head, &empty); err != nil || patch != "" {
		t.Fatal(patch, err)
	}
}

func TestFeedbackFinalizersProseNoOp(t *testing.T) {
	if runParallelComponentProcess(t) {
		return
	}
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.x.f.iterationEffects = nil
	f.selectReplyOnly()
	f.comments, f.inline, f.reviews = []any{}, []any{}, []any{}
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["finalizers"] = []any{value.Map{"skill": "dk-workflows:dk-plain-english"}}
	prior := f.x.f.semanticReport
	f.x.f.semanticReport = func(id string, report value.Map) value.Map {
		report = prior(id, report)
		if strings.HasSuffix(id, "/finalizers/0/work") {
			candidate := value.Obj(value.Obj(f.x.f.observed[id]["inputs"])["prose_candidate"])
			report["prose_cleanup"] = value.Map{"baseline": candidate["baseline"], "head": candidate["head"], "output": candidate["head"]}
			report["validation"] = []any{"No eligible prose in first.go"}
			for _, key := range []string{"changed_locations", "reference_verification_limits", "unresolved_ambiguities"} {
				report[key] = []any{}
			}
		}
		return report
	}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status["error"], err, iterationReport(status)["error"])
	}
	root := f.x.f.id + "/pr-iteration/own_pr/finalizers/0/work"
	in := value.Obj(f.x.f.observed[root]["inputs"])
	verified := value.Obj(f.x.f.observed[root+"/finalizer-verification"]["inputs"])
	if in["prose_candidate"] == nil || !value.Equal(in["prose_candidate"], verified["prose_candidate"]) {
		t.Fatal("missing independent candidate verification")
	}
}
