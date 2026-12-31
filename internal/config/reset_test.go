package config

import (
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"testing"
)

func TestConfigurationResetRecovery(t *testing.T) {
	t.Parallel()
	const skill = "dk-workflows:dk-ci"
	const repo = "github.com/o/r"
	for _, target := range []string{"options", "behavior"} {
		t.Run(target, func(t *testing.T) {
			l := loader(t)
			user, _ := l.ScopePath("")
			local, _ := l.ScopePath(repo)
			inherited := value.Map{"options": value.Map{"timeout_seconds": 80}, "behavior": value.Map{"default": value.Map{"override": "user instruction"}}}
			if err := storage.Write(user, value.Map{"skill_defaults": value.Map{skill: inherited}}); err != nil {
				t.Fatal(err)
			}
			entry := value.Map{"options": value.Map{"timeout_seconds": 75}, "behavior": value.Map{"default": value.Map{"override": "local instruction"}, "failure-diagnosis": value.Map{"append": "keep this"}}}
			original := value.Map{"skill_defaults": value.Map{skill: entry}, "extensions": value.Map{"foreign": value.Map{"opaque": true}}}
			if err := storage.Write(local, original); err != nil {
				t.Fatal(err)
			}
			reset := value.Map{"target": target}
			if target == "behavior" {
				reset["role"] = "default"
			}
			a, err := l.PrepareReset("reset", "Restore inherited settings", repo, skill, reset)
			if err != nil {
				t.Fatal(err)
			}
			a, err = DecodeAdmission(value.Clone(a))
			if err != nil {
				t.Fatal(err)
			}
			stop := errors.New("after replacement")
			_, err = l.admit(t.Context(), a, func(path string, v any) error {
				if err := storage.Write(path, v); err != nil {
					return err
				}
				if path == local {
					return stop
				}
				return nil
			})
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
			reopened := Loader{Locations: l.Locations}
			if _, err = reopened.admit(t.Context(), a, func(path string, v any) error {
				if path == local {
					t.Fatal("reset repeated on restart")
				}
				return storage.Write(path, v)
			}); err != nil {
				t.Fatal(err)
			}
			history, err := reopened.AdmissionHistory(repo, "settings", a.ID)
			if err != nil {
				t.Fatal(err)
			}
			old := entry["options"]
			if target == "behavior" {
				old = value.Obj(entry["behavior"])["default"]
			}
			before := value.List(history["preimages"])
			if len(before) != 1 || !value.Equal(value.Obj(before[0])["value"], old) {
				t.Fatal(before)
			}
			want := value.Clone(original).(value.Map)
			saved := value.Obj(value.Obj(want["skill_defaults"])[skill])
			if target == "behavior" {
				delete(value.Obj(saved["behavior"]), "default")
			} else {
				delete(saved, "options")
			}
			if got, err := storage.Read(local); err != nil || !value.Equal(got, want) {
				t.Fatal(got, err)
			}
			if target == "behavior" {
				got, err := reopened.Behavior(skill, "default", repo, "", nil, nil)
				if err != nil || got.Prompt != "user instruction" {
					t.Fatal(got, err)
				}
			} else {
				got, err := reopened.Effective(skill, repo, "", nil)
				if err != nil || !value.Equal(got.Options["timeout_seconds"], 80) {
					t.Fatal(got, err)
				}
			}
			if err := storage.Write(local, original); err != nil {
				t.Fatal(err)
			}
			if _, err := reopened.Admit(t.Context(), a); err == nil {
				t.Fatal("reset replayed over restored settings")
			}
		})
	}
}

func TestConfigurationResetBoundaries(t *testing.T) {
	t.Parallel()
	l := loader(t)
	skill := "dk-workflows:dk-ci"
	for _, raw := range []value.Map{nil, {"target": "options", "role": "default"}, {"target": "options", "path": "other"}, {"target": "behavior"}, {"target": "behavior", "role": "missing"}, {"target": "workflow"}} {
		if _, err := l.PrepareReset("reset", "Restore settings", "", skill, raw); err == nil {
			t.Fatal(raw)
		}
	}
	a, err := l.PrepareReset("reset", "Restore settings", "", skill, value.Map{"target": "options"})
	if err != nil {
		t.Fatal(err)
	}
	a.Patch = value.Map{"schema_version": 1}
	if _, err = l.Admit(t.Context(), a); err == nil {
		t.Fatal("mixed reset accepted")
	}
	a.Patch = value.Map{}
	if _, err = l.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	path, _ := l.ScopePath("")
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created absent settings", err)
	}
}
