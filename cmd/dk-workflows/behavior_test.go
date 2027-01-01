package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBehaviorCommand(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	for _, arg := range []string{"--roles", "--section=sources"} {
		var out bytes.Buffer
		err := command(t.Context(), []string{"config", "behavior-show", "--skill", "dk-workflows:dk-ci", "--directory", t.TempDir(), arg}, &out, io.Discard, loc)
		if err != nil {
			t.Fatal(err)
		}
		report, err := value.Object(out.Bytes())
		if err != nil || report["effective"] != nil || report["default"] != nil || arg == "--roles" && len(value.List(report["roles"])) < 2 || arg != "--roles" && report["sources"] == nil {
			t.Fatal(report, err)
		}
	}
}

func TestSkillPlanCommand(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	for _, action := range []string{"skill-show", "skill-plan"} {
		args := []string{"config", action, "--skill", "dk-workflows:dk-pr-fix", "--directory", t.TempDir()}
		if action == "skill-plan" {
			args = append(args, "--kind", "finalizers", "--resolved")
		}
		var out bytes.Buffer
		if err := command(t.Context(), args, &out, io.Discard, loc); err != nil {
			t.Fatal(err)
		}
		report, err := value.Object(out.Bytes())
		if err != nil || report["options"] == nil || (action == "skill-plan") != (len(value.List(report["resolved_groups"])) > 0) {
			t.Fatal(err, report)
		}
	}
}

func TestSkillPreflightCommand(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	path := filepath.Join(t.TempDir(), "skills.json")
	args := []string{"config", "skill-preflight", "--skill", "dk-workflows:dk-plain-english", "--directory", t.TempDir(), "--available", path}
	for _, raw := range []string{"[]", `["dk-workflows:dk-plain-english"]`, "{}"} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := command(t.Context(), args, &out, io.Discard, loc)
		if raw == "{}" {
			if err == nil {
				t.Fatal("malformed inventory")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		report, err := value.Object(out.Bytes())
		if err != nil || report["ready"] != (raw != "[]") {
			t.Fatal(report, err)
		}
	}
}

func TestWorkflowProcessCommands(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	invoke := func(args ...string) value.Map {
		t.Helper()
		var out bytes.Buffer
		if err := command(t.Context(), append(append([]string{"config"}, args...), "--directory", dir, "--repository", "github.com/o/r"), &out, io.Discard, loc); err != nil {
			t.Fatal(err)
		}
		report, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	if value.Obj(invoke("show", "--scope", "user", "--section", "rules")["rules"])["source"] != "default" {
		t.Fatal("user scope")
	}
	selected := invoke("show", "--section", "completion", "--section", "workflow")
	if len(selected) != 2 || value.Obj(selected["completion"])["source"] != "default" || selected["workflow"] == nil {
		t.Fatal(selected)
	}
	if len(value.Obj(invoke("show")["settings"])) != 0 || len(value.Obj(value.Obj(invoke("show", "--expanded")["settings"])["processes"])) != 6 {
		t.Fatal("scope expansion")
	}
	path := filepath.Join(dir, "skills.json")
	if err := os.WriteFile(path, []byte(`["dk-workflows:dk-issue"]`), 0600); err != nil {
		t.Fatal(err)
	}
	if invoke("preflight", "--process", "issue", "--available", path)["ready"] != true || invoke("preflight", "--available", path)["ready"] != false {
		t.Fatal("process scope ignored")
	}
}

func TestConfigurationApplyRequiresApproval(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	path := filepath.Join(t.TempDir(), "admission.json")
	if err := os.WriteFile(path, []byte(`{"domain":"settings","patch":{"arbitrary":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--input", path}, {"--request-id", "missing"}, {"--input", path, "--request-id", "missing"}} {
		var out bytes.Buffer
		if err := command(t.Context(), append([]string{"config", "apply"}, args...), &out, io.Discard, loc); err == nil || out.Len() != 0 {
			t.Fatal(args, out.String(), err)
		}
	}
}

func TestConfigHistoryCommands(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	tasks, _ := loc.Path("tasks")
	dir := filepath.Join(tasks, "configuration-history")
	const id = "cfg-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(filepath.Join(dir, id+".json"), value.Map{"id": id, "ask": "Private original", "status": "open", "context": value.Map{}}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"history", "--status", "open"}, {"request-show", "--request-id", id, "--section", "ask"}} {
		var out bytes.Buffer
		if err := command(t.Context(), append([]string{"config"}, args...), &out, io.Discard, loc); err != nil {
			t.Fatal(err)
		}
		got, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if args[0] == "history" {
			if len(value.List(got["requests"])) != 1 || bytes.Contains(out.Bytes(), []byte("Private original")) {
				t.Fatal(got)
			}
		} else if got["ask"] != "Private original" {
			t.Fatal(got)
		}
	}
}

func TestConfigRequestCommands(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	path := filepath.Join(t.TempDir(), "ask.txt")
	if err := os.WriteFile(path, []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"start", "--ask-file", path}, {"start", "--input", path}, {"answer", "--request-id", "missing", "--input", path}, {"resume"}, {"cancel", "--reason", "stop"}, {"status", "--request-id", "../foreign"}} {
		var out bytes.Buffer
		if err := command(t.Context(), append([]string{"config", "request"}, args...), &out, io.Discard, loc); err == nil || out.Len() != 0 {
			t.Fatal(args, err, out.String())
		}
	}
}

func TestConfigRequestList(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	var out bytes.Buffer
	if err := command(t.Context(), []string{"config", "request", "list", "--directory", t.TempDir(), "--state", "blocked", "--limit", "1"}, &out, io.Discard, loc); err != nil {
		t.Fatal(err)
	}
	report, err := value.Object(out.Bytes())
	if err != nil || !value.Equal(report["requests"], []any{}) || report["next_before"] != "" {
		t.Fatal(report, err)
	}
}
