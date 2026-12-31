package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func compatibilityEngine(t *testing.T, worker Worker) Engine {
	t.Helper()
	e := reviewerEngine(t, worker)
	path, err := e.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-reviewers-run": value.Map{"options": value.Map{"reviewers": []any{"test:ordinary"}}}}}); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestBundledCompatibility(t *testing.T) {
	t.Parallel()
	e := compatibilityEngine(t, &ManagedWorker{})
	e.Lifecycle = &tasks.Workflow{}
	rt := Runtime{Engine: &e, Workspace: &gitstate.Workspace{}}
	rt.Bind()
	report, err := storage.Read("../../upstream/inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var skills []string
	for _, raw := range value.List(report["skills"]) {
		skill := value.String(value.Obj(raw)["skill"])
		skills = append(skills, skill)
		settings, err := e.Config.Effective(skill, "", "", nil)
		if err != nil {
			t.Fatal(skill, err)
		}
		if skill == "dk-workflows:dk-pr-iter" {
			for route, want := range map[string]string{"own_pr": fixOwner, "other_pr": incomingOwner} {
				if value.Obj(value.Obj(settings.Options["routes"])[route])["skill"] != want {
					t.Fatal(route, settings.Options)
				}
			}
		}
		req := Request{ID: "compat", Invocation: config.Invocation{Skill: skill, Required: true}}
		if skill == postReviewSkill {
			req.Inputs = value.Map{"publication": value.Map{}}
		}
		if err := e.Preflight(req); err != nil {
			t.Error(skill, err)
		}
		if controlled[skill] || skill == "dk-workflows:dk-pr-feedback-read" || skill == "dk-workflows:dk-pr-feedback-address" {
			if !e.isController(req) {
				t.Errorf("missing controller %s", skill)
			}
		}
	}
	skills = append(skills, config.ValidationSkill, config.RepoDecisions, config.DevelopSkill)
	slices.Sort(skills)
	if !slices.Equal(skills, config.Catalog()) {
		t.Fatal(skills, config.Catalog())
	}
	delete(e.Handlers, issueProvider)
	if e.Preflight(Request{ID: "missing", Invocation: config.Invocation{Skill: fixOwner}}) == nil {
		t.Fatal("missing fix controller accepted")
	}
}

func TestDefaultFixPlan(t *testing.T) {
	t.Parallel()
	stub := func(_ context.Context, r Request) (Outcome, error) {
		return complete(r, value.Map{"skill": r.Invocation.Skill}), nil
	}
	e := compatibilityEngine(t, workerFunc(stub))
	rt := Runtime{Engine: &e}
	rt.Bind()
	e.BeforeLeaf, e.AfterLeaf = nil, nil
	for skill := range e.Handlers {
		e.Handlers[skill] = stub
	}
	out, err := e.Execute(t.Context(), Request{ID: "fix", Invocation: config.Invocation{Skill: fixOwner, Required: true}, Inputs: value.Map{"action": "inspect", "publication": value.Map{}}})
	if err != nil || !out.Complete {
		t.Fatal(err, out.State)
	}
	rows := out.Report["tasks"].([]Outcome)
	want := []string{
		issueProvider, "dk-workflows:dk-pr-feedback-read", "dk-workflows:dk-pr-decisions",
		"dk-workflows:dk-pr-feedback-address", publishSkill, "dk-workflows:dk-pr-split",
		"dk-workflows:dk-pr-description", "", config.Simplifier,
		"dk-workflows:dk-pr-feedback-address", publishSkill,
		"dk-workflows:dk-plain-english", "dk-workflows:dk-commit-split", "dk-workflows:dk-pr-decisions",
		"dk-workflows:dk-pr-description", "dk-workflows:dk-pr-feedback-reply", "dk-workflows:dk-ci", publishSkill,
	}
	if len(rows) != len(want) {

		t.Fatal(len(rows))
	}
	for i, skill := range want {
		if skill == "" {
			nested := rows[i].Report["tasks"].([]Outcome)
			if len(nested) != 1 || nested[0].Report["skill"] != "test:ordinary" {
				t.Fatal(nested)
			}
		} else if rows[i].Report["skill"] != skill {
			t.Fatal(i, skill, rows[i].Report)
		}
	}
}
