package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestServicePolicyRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: filepath.Join(dir, "policy.json")}
	save := func(profile string) {
		t.Helper()
		if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"`+profile+`"}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("observe")
	const repo = "github.com/o/r"
	loc := storage.Locations{Home: t.TempDir()}
	input := inputFixture(t)
	input.PR = "https://github.com/o/r/pull/1"
	input.Inputs = value.Map{"service_policy": "autonomous", "permissions": value.Map{"push_commits": true}}
	gate, err := source.Admit(repo, input.Directory)
	if err != nil {
		t.Fatal(err)
	}
	run := func(call context.Context, id string, in Input) (value.Map, error) {
		if servicepolicy.Check(call, repo, "push_commits") == nil || servicepolicy.Check(call, repo) != nil {
			t.Error("job lost its policy")
		}
		return nil, errors.New("stop for restart")
	}
	start := func(parent context.Context) *Manager {
		m, err := New(parent, loc, run)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := m.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return m
	}
	m := start(gate.Bind(ctx))
	if _, err := m.Start(ctx, Input{Skill: "dk-workflows:dk-config", Request: "Save", PR: input.PR, Directory: input.Directory, Inputs: value.Map{"apply_settled": true}}); err == nil || !strings.Contains(err.Error(), "apply_settled") {
		t.Fatal("service accepted interactive authorization", err)
	}
	other := input
	other.PR = "https://github.com/o/other/pull/1"
	if _, err := m.Start(ctx, other); err == nil {
		t.Fatal("repository mismatch")
	}
	result, err := m.Start(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(result["id"])
	waitTerminal(t, m, id)
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	interactive := start(ctx)
	if _, err := interactive.Resume(ctx, id, tasks.Continuation{}); err == nil || !strings.Contains(err.Error(), "original service policy") {
		t.Fatal(err)
	}
	if _, err := interactive.Start(gate.Bind(ctx), input); err == nil {
		t.Fatal("manager dropped caller restriction")
	}
	save("autonomous")
	changed, err := source.Admit(repo, input.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(changed.Bind(ctx)).Resume(ctx, id, tasks.Continuation{}); err == nil || !strings.Contains(err.Error(), "original service policy") {
		t.Fatal(err)
	}
	save("observe")
	restored := start(gate.Bind(ctx))
	if _, err := restored.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, restored, id)
}
