package config

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestScopedBehaviorReplacementAppendAndNullReset(t *testing.T) {
	t.Parallel()
	l := loader(t)
	skill := "dk-workflows:dk-ci"
	user, _ := l.ScopePath("")
	repo, _ := l.ScopePath("github.com/o/r")
	if err := storage.Write(user, value.Map{"skill_defaults": value.Map{skill: value.Map{"behavior": value.Map{"default": value.Map{"override": "user replacement", "append": "user addition"}, "failure-diagnosis": value.Map{"override": "unused sibling"}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(repo, value.Map{"skill_defaults": value.Map{skill: value.Map{"behavior": value.Map{"default": value.Map{"append": "repository addition"}}}}}); err != nil {
		t.Fatal(err)
	}
	b, err := l.Behavior(skill, "default", "github.com/o/r", "", nil, nil)
	if err != nil || b.Prompt != "user replacement\n\nrepository addition" || b.Sources["override"] != user || strings.Contains(b.Prompt, "unused sibling") {
		t.Fatal(b, err)
	}
	b, err = l.Behavior(skill, "default", "github.com/o/r", "", value.Map{"default": value.Map{"override": nil, "append": nil}}, nil)
	if err != nil || b.Overridden || strings.Contains(b.Prompt, "user replacement") || strings.Contains(b.Prompt, "repository addition") {
		t.Fatal(b, err)
	}
	if _, err = l.Behavior(skill, "unknown", "", "", nil, nil); err == nil {
		t.Fatal("unknown native role accepted")
	}
}

func TestBehaviorSections(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const skill = "dk-workflows:dk-ci"
	edits := value.Map{"failure-diagnosis": value.Map{"override": "private override", "append": "append"}}
	for _, section := range []string{"", "default", "effective", "sources"} {
		report, err := l.InspectBehavior(skill, "failure-diagnosis", "github.com/o/r", "", edits, nil, section)
		if err != nil {
			t.Fatal(err)
		}
		if (section == "" || section == "default") != (value.Text(report["default"]) && value.Text(report["default_path"])) {
			t.Fatal(report)
		}
		if (section == "" || section == "effective") != (report["effective"] == "private override\n\nappend" && report["overridden"] == true) {
			t.Fatal(report)
		}
		if (section == "" || section == "sources") != (value.Obj(report["sources"])["override"] == "invocation") {
			t.Fatal(report)
		}
		if _, err := l.InspectBehavior(skill, "failure-diagnosis", "", "", edits, value.Map{"timeout_seconds": -1}, section); err == nil {
			t.Fatal("invalid options accepted for", section)
		}
	}
	if _, err := l.InspectBehavior(skill, "default", "", "", nil, nil, "unknown"); err == nil {
		t.Fatal("unknown section")
	}
}
