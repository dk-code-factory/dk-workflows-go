package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReviewerScheduleSchemaAndScopes(t *testing.T) {
	t.Parallel()
	l := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	for _, schedule := range []string{"each_cycle", "start", "end", "both"} {
		raw := value.Map{"skill": "test:review", "schedule": schedule}
		groups, _, err := l.Plan("dk-workflows:dk-pr-reviewers-run", "reviewers", "", "", value.Map{"reviewers": []any{raw}})
		if err != nil || groups[0][0].Schedule != schedule {
			t.Fatal(groups, err)
		}
		_, _, err = l.Plan("dk-workflows:dk-pr-fix", "tasks", "", "", value.Map{"tasks": []any{raw}})
		if err == nil {
			t.Fatal("schedule accepted outside reviewer list")
		}
	}
	for _, schedule := range []any{"", "sometimes", false, []any{"start", "end"}} {
		_, err := ParseInvocation(value.Map{"skill": "test:review", "schedule": schedule})
		if err == nil {
			t.Fatal("invalid schedule accepted", schedule)
		}
	}
	p, _ := l.ScopePath("")
	if err := storage.Write(p, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-reviewers-run": value.Map{"options": value.Map{"reviewers": []any{value.Map{"skill": "test:review", "schedule": "both"}}}}}}); err != nil {
		t.Fatal(err)
	}
	groups, _, err := l.Plan("dk-workflows:dk-pr-reviewers-run", "reviewers", "", "", nil)
	if err != nil || groups[0][0].Schedule != "both" {
		t.Fatal(groups, err)
	}
}
