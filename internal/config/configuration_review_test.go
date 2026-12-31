package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func reviewFixture(t *testing.T, l Loader, id, scope string, options value.Map) (Admission, value.Map) {
	t.Helper()
	a, err := l.PrepareOptions(id, "Change the timeout", scope, "dk-workflows:dk-ci", options)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "github.com/o/r"
	preview, err := l.ReviewContext(a, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	r := &ConfigurationReview{Repository: repo, Fingerprint: value.String(preview["fingerprint"]), Reviewed: []any{}, Relations: []any{}, Summary: "Review earlier timeout choices"}
	for _, item := range value.List(preview["candidates"]) {
		old := value.Obj(item)
		r.Reviewed = append(r.Reviewed, decisionKey(value.String(old["request"]), value.String(old["id"])))
	}
	a.Review = r
	return a, preview
}

func TestConfigurationDecisionSupersession(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := t.Context()
	first, _ := reviewFixture(t, l, "one", "", value.Map{"timeout_seconds": 41, "poll_interval_seconds": 3})
	if _, err := l.Admit(ctx, first); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "github.com/o/r"} {
		a, preview := reviewFixture(t, l, "next", scope, value.Map{"timeout_seconds": 52})
		if scope != "" {
			a, preview = reviewFixture(t, l, "exception", scope, value.Map{"timeout_seconds": 100})
		}
		if len(a.Review.Reviewed) != 2 {
			t.Fatal(preview)
		}
		if _, err := l.Admit(ctx, a); err == nil || !strings.Contains(err.Error(), "explicit conflict") {
			t.Fatal(err)
		}
		var earlier value.Map
		for _, item := range value.List(preview["candidates"]) {
			d := value.Obj(item)
			path := value.List(d["path"])
			if path[len(path)-1] == "timeout_seconds" {
				earlier = d
			}
		}
		next := value.Obj(value.List(preview["decisions"])[0])
		rel := value.Map{"request": earlier["request"], "decision": earlier["id"], "new_decision": next["id"], "choice": "replace", "evidence": a.Request}
		a.Review.Relations = []any{rel}
		if scope != "" {
			if _, err := l.Admit(ctx, a); err == nil || !strings.Contains(err.Error(), "exception") {
				t.Fatal(err)
			}
			rel["choice"] = "exception"
		} else {
			rel["choice"] = "preserve"
			if _, err := l.Admit(ctx, a); err == nil {
				t.Fatal("same-scope conflict preserved")
			}
			rel["choice"] = "replace"
		}
		a, err := DecodeAdmission(value.Clone(a))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err = l.Admit(ctx, a); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, preview := reviewFixture(t, l, "inspect", "", value.Map{"timeout_seconds": 120})
	got := map[string]bool{}
	for _, item := range value.List(preview["candidates"]) {
		d := value.Obj(item)
		got[value.String(d["repository"])+"/"+value.String(value.List(d["path"])[3])+"/"+stringifyDecision(value.Obj(d["after"])["value"])] = true
	}
	if len(got) != 3 || !got["/poll_interval_seconds/3"] || !got["/timeout_seconds/52"] || !got["github.com/o/r/timeout_seconds/100"] {
		t.Fatal(got)
	}
}
func stringifyDecision(v any) string { b, _ := value.Canonical(v); return string(b) }

func TestConfigurationReviewNewCandidateStalesAdmission(t *testing.T) {
	t.Parallel()
	l := loader(t)
	a, _ := reviewFixture(t, l, "one", "github.com/o/r", value.Map{"timeout_seconds": 41})
	other, _ := reviewFixture(t, l, "other", "", value.Map{"poll_interval_seconds": 3})
	if _, err := l.Admit(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Admit(t.Context(), a); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatal(err)
	}
	_, preview := reviewFixture(t, l, "two", "github.com/o/r", value.Map{"timeout_seconds": 41})
	if len(value.List(preview["candidates"])) != 1 {
		t.Fatal(preview)
	}
}

func TestConfigurationUpstreamDecisionVisibility(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root, _ := l.Locations.Path("tasks")
	history := filepath.Join(root, "configuration-history")
	if err := storage.Atomic(history+".lock", nil); err != nil {
		t.Fatal(err)
	}
	id := "cfg-0123456789abcdef0123456789abcdef"
	request := value.Map{"id": id, "status": "applied", "context": value.Map{"repository": "remote:github.com/o/r"}, "operations": []any{value.Map{"domain": "skill", "scope": "repo"}}, "decisions": []any{value.Map{"id": "d-1", "operation": 0, "path": []any{"skill_defaults", "dk-workflows:dk-ci", "options", "timeout_seconds"}, "after": value.Map{"present": true, "value": 42}}}, "assessment": value.Map{"summary": "earlier decision"}}
	if err := storage.Write(filepath.Join(history, id+".json"), request); err != nil {
		t.Fatal(err)
	}
	a, preview := reviewFixture(t, l, "one", "github.com/o/r", value.Map{"timeout_seconds": 50})
	if !value.Equal(a.Review.Reviewed, []any{id + "/d-1"}) {
		t.Fatal(preview)
	}
	other, err := l.ReviewContext(a, "github.com/other/r", "")
	if err != nil || len(value.List(other["candidates"])) != 0 {
		t.Fatal(other, err)
	}
	inherited, err := l.ReviewContext(a, "github.com/other/r", "github.com/o/r")
	if err != nil || len(value.List(inherited["candidates"])) != 1 {
		t.Fatal(inherited, err)
	}
}
