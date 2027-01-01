package tasks

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWorkflowReviewerSelection(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{reviewOwner, fixOwner} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			ctx, s, item, _ := taskDefinitionFixture(t)
			loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
			path, err := loader.ScopePath(value.String(s.Subject["repository"]))
			if err != nil {
				t.Fatal(err)
			}
			policy := value.Map{"enabled": true, "priority": "change-first", "reviewer": value.Map{"skill": "dk-workflows:dk-code-simplify", "required": true}}
			runner := value.Map{"skill": reviewerRunner, "instructions": "Parent review directions", "options": value.Map{"reviewers": []any{"example:inspect", "example:other"}}}
			options := value.Map{"alternatives": value.Map{"enabled": false}, "tasks": []any{runner}, "simplification": policy}
			write := func() {
				t.Helper()
				if err := storage.Write(path, value.Map{"skill_defaults": value.Map{owner: value.Map{"options": options}}}); err != nil {
					t.Fatal(err)
				}
			}
			write()
			item["kind"], item["skill"], item["selection"], item["index"] = "skill", owner, "tasks", 0
			definition := value.Obj(item["definition"])
			definition["skill_identity"] = reviewerRunner
			definition["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": "1", "passes": []any{}}
			capture := func(item value.Map) (value.Map, Capture) {
				t.Helper()
				spec, err := s.taskDefinition(ctx, value.Clone(item).(value.Map), false)
				if err != nil {
					t.Fatal(err)
				}
				c, err := CaptureSpec(ctx, spec)
				if err != nil {
					t.Fatal(err)
				}
				return spec, c
			}
			rejectOverride := func() {
				t.Helper()
				copy := value.Clone(item).(value.Map)
				resources := value.Obj(value.Obj(copy["definition"])["resources"])
				resources["simplification_runtime"] = resources["input"]
				if _, err := s.taskDefinition(ctx, copy, false); err == nil || !strings.Contains(err.Error(), "reserved simplification") {
					t.Fatal(err)
				}
			}
			rejectOverride()
			spec, _ := capture(item)
			settings := value.Obj(spec["options"])
			if len(value.List(value.Obj(settings["configured"])["reviewers"])) != 3 {
				t.Fatal("missing composed leaf")
			}
			item["workflow"] = settings["workflow"]
			item["skill"], item["selection"] = reviewerRunner, "reviewers"
			definition["skill_identity"] = "example:inspect"
			noProof := value.Clone(item).(value.Map)
			delete(value.Obj(noProof["definition"]), "native_review")
			if _, err := s.taskDefinition(ctx, noProof, false); err == nil {
				t.Fatal("missing reviewer proof contract accepted")
			}
			ordinary, first := capture(item)
			if !strings.Contains(value.String(value.Obj(ordinary["task"])["instructions"]), "Parent review directions") || !value.Equal(value.Obj(ordinary["options"])["process_permissions"], settings["process_permissions"]) {
				t.Fatal("parent binding missing")
			}
			item["index"] = 2
			definition["skill_identity"] = "dk-workflows:dk-code-simplify"
			rejectOverride()
			original, simplification := capture(item)
			if !strings.Contains(value.String(value.Obj(original["task"])["instructions"]), "within changed hunks") {
				t.Fatal("missing scope")
			}
			prepared, err := s.PrepareTasks(ctx, value.Map{"tasks": []any{item}, "run": "review", "cycle": "one"})
			if err != nil || value.Obj(value.List(prepared["tasks"])[0])["key"] != simplification.Key {
				t.Fatal(prepared, err)
			}
			value.Obj(runner["options"])["reviewers"] = []any{"example:inspect", "example:replacement"}
			write()
			for _, assignment := range []value.Map{ordinary, original} {
				if _, err := CaptureSpec(ctx, assignment); err != nil {
					t.Fatal("sibling invalidated assignment", err)
				}
			}
			policy["priority"] = "code-first"
			write()
			if _, err := CaptureSpec(ctx, original); err == nil {
				t.Fatal("stale simplification accepted")
			}
			if got, err := CaptureSpec(ctx, ordinary); err != nil || got.Fingerprint != first.Fingerprint {
				t.Fatal("affected ordinary reviewer", err)
			}
			_, changed := capture(item)
			if changed.Key != simplification.Key || changed.Fingerprint == simplification.Fingerprint {
				t.Fatal("unexpected simplification identity")
			}
			runner["instructions"] = "Changed parent"
			write()
			if _, err := CaptureSpec(ctx, ordinary); err == nil {
				t.Fatal("stale parent accepted")
			}
			item["options"] = value.Map{"execution": "parallel"}
			if _, err := s.taskDefinition(ctx, item, false); err == nil {
				t.Fatal("overrode live parent options")
			}
			delete(item, "options")
			runner["skill"] = "example:replacement"
			delete(runner, "options")
			write()
			if _, err := s.taskDefinition(ctx, item, false); err == nil {
				t.Fatal("missing parent runner")
			}
		})
	}
}
