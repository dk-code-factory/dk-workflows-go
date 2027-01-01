package alternatives

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestEvaluateIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	const repo = "github.com/o/r"
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		data, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q")
	commit := func() {
		git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "test")
	}
	commit()
	pin := git("rev-parse", "HEAD")
	comparison := legacyComparison()
	comparison["rubric"], comparison["target_revision"] = "api", pin
	delete(comparison, "anchors")
	for i, raw := range value.List(comparison["solutions"]) {
		option := value.Obj(raw)
		if i == 0 {
			option["kind"], option["id"] = "alternative", "design"
		}
		option["ratings"], option["rating_evidence"] = value.Map{"quality": 90 - i*30}, value.Map{"quality": "issue"}
	}
	selection := value.Map{"mode": "auto", "choice": "design", "confident": true, "sensitivity": "stable", "reason": "best quality", "evidence": []any{"issue"}, "rejection_reasons": value.Map{"smallest": "lower quality"}}
	input := value.Map{"assessment": featureAssessment(), "comparison": comparison, "selection": selection}
	evaluate := func(input value.Map) (value.Map, error) {
		return EvaluateIssue(ctx, loader, repo, "", dir, "HEAD", input)
	}
	result, err := evaluate(input)
	if err != nil || result["choice"] != "design" || result["can_prompt"] != true {
		t.Fatal(result, err)
	}
	overrides := value.Map{"policy_options": value.Map{"selection": value.Map{"mode": "manual"}}, "alternatives_options": value.Map{"selection": value.Map{"mode": "automatic"}}}
	result, err = evaluate(value.Merge(input, overrides))
	if err != nil || result["can_prompt"] != false {
		t.Fatal(result, err)
	}
	for _, patch := range []value.Map{{"selection": value.Map{"choice": "smallest"}}, {"selection": value.Map{"reason": ""}}, {"selection": value.Map{"rejection_reasons": value.Map{"other": "extra"}}}, {"skill": "dk-workflows:dk-pr-alternatives"}, {"options": "invalid"}, {"policy_options": value.Map{"unknown": true}}} {
		if _, err := evaluate(value.Merge(input, patch)); err == nil {
			t.Fatal(patch)
		}
	}
	source := filepath.Join(dir, "answer")
	selection["mode"], selection["user_source"] = "manual", source
	if err := os.WriteFile(source, []byte("choose design"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluate(input); err == nil {
		t.Fatal("uncited answer")
	}
	selection["evidence"] = []any{source}
	if _, err := evaluate(input); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluate(value.Merge(input, overrides)); err == nil {
		t.Fatal("manual accepted for automatic mode")
	}
	commit()
	if _, err := evaluate(input); err == nil {
		t.Fatal("changed target accepted")
	}
}

func TestAlternativesPolicy(t *testing.T) {
	t.Parallel()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	for _, skill := range []string{issueSkill, "dk-workflows:dk-pr-alternatives"} {
		options, err := Policy(loader, "github.com/o/r", "", value.Map{"skill": skill, "options": value.Map{"alternatives": value.Map{"auto_pick": value.Map{"min_score_gap": 21}}}, "policy_options": value.Map{"evaluation_prompt": "controller"}, "alternatives_options": value.Map{"evaluation_prompt": "provider"}})
		if err != nil || options["evaluation_prompt"] != "provider" || !value.Equal(value.Obj(options["selection"])["min_score_gap"], 21) {
			t.Fatal(options, err)
		}
	}
}
