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
