package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func testAdmission(id, scope string, raw, patch value.Map) Admission {
	return Admission{ID: id, Scope: scope, Domain: "settings", Expected: value.MustDigest(raw), Patch: patch, Request: "Use CI and preserve the existing settings", Source: "user:request-46", Quote: "Use CI"}
}
func TestConfigurationAdmissionPrecedenceHistoryAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := loader(t)
	repo, upstream := "github.com/o/r", "github.com/up/r"
	user := value.Map{"schema_version": 1, "extensions": value.Map{"foreign": value.Map{"untouched": []any{"original"}}}, "validation": value.Map{"constraints": []any{"no_local_broad"}}, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 71}}}}
	p, _ := l.ScopePath("")
	if err := storage.Write(p, user); err != nil {
		t.Fatal(err)
	}
	for n, scope := range []string{upstream, repo} {
		a := testAdmission("admit", scope, value.Map{}, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 80 + n}}}, "validation": value.Map{"broad_location": "local"}})
		if _, err := l.Admit(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	a := testAdmission("user-change", "", user, value.Map{"validation": value.Map{"broad_location": "ci"}})
	result, err := l.Admit(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	after, err := storage.Read(p)
	if err != nil || !value.Equal(after["extensions"], user["extensions"]) || !value.Equal(value.Obj(after["validation"])["constraints"], []any{"no_local_broad"}) {
		t.Fatal(after, err)
	}
	reopened := Loader{Locations: l.Locations}
	effective, err := reopened.Effective("dk-workflows:dk-ci", repo, upstream, nil)
	if err != nil || value.Int(effective.Options["timeout_seconds"]) != 81 || effective.Validation.BroadLocation != "local" || len(effective.Validation.Constraints) != 1 {
		t.Fatal(effective, err)
	}
	effective, err = reopened.Effective("dk-workflows:dk-ci", repo, upstream, value.Map{"timeout_seconds": 92})
	if err != nil || value.Int(effective.Options["timeout_seconds"]) != 92 || effective.Provenance["timeout_seconds"] != "invocation" {
		t.Fatal(effective, err)
	}
	history, err := reopened.AdmissionHistory("", "settings", a.ID)
	if err != nil || history["previous"] != a.Expected || len(value.List(history["preimages"])) != 1 || history["current"] != result["current"] {
		t.Fatal(history, err)
	}
	if _, err = reopened.Admit(ctx, a); err != nil {
		t.Fatal("same exact operation failed after restart", err)
	}
	a.Request += " changed permission"
	if _, err = reopened.Admit(ctx, a); err == nil {
		t.Fatal("same id accepted a changed request")
	}
}
func TestConfigurationAdmissionInterruptedBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"intent", "replacement", "receipt"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			l := loader(t)
			a := testAdmission("stable", "github.com/o/r", value.Map{}, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 73}}}})
			path, _ := l.ScopePath(a.Scope)
			writes := 0
			_, err := l.admit(context.Background(), a, func(p string, v any) error {
				writes++
				if err := storage.Write(p, v); err != nil {
					return err
				}
				if boundary == "intent" && p != path || boundary == "replacement" && p == path || boundary == "receipt" && strings.HasSuffix(p, ".receipt.json") {
					return errors.New("process lost after durable boundary")
				}
				return nil
			})
			if err == nil {
				t.Fatal("interruption did not fire")
			}
			history, err := l.AdmissionHistory(a.Scope, a.Domain, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			historyBytes, _ := value.Canonical(history)
			reopened := Loader{Locations: l.Locations}
			recoveryWrites := 0
			result, err := reopened.admit(context.Background(), a, func(p string, v any) error { recoveryWrites++; return storage.Write(p, v) })
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if boundary == "receipt" {
				want = 0
			}
			if boundary == "intent" {
				want = 2
			}
			if recoveryWrites != want {
				t.Fatalf("writes=%d, expected %d", recoveryWrites, want)
			}
			raw, err := storage.Read(path)
			if err != nil || value.MustDigest(raw) != result["current"] {
				t.Fatal(raw, err)
			}
			again, err := reopened.AdmissionHistory(a.Scope, a.Domain, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := value.Canonical(again)
			if string(b) != string(historyBytes) {
				t.Fatal("recovery rewrote history")
			}
			if _, err = reopened.admit(context.Background(), a, func(string, any) error { t.Fatal("completed operation wrote again"); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestConfigurationAdmissionRejectsChangedDamagedAndNewerState(t *testing.T) {
	t.Parallel()
	l := loader(t)
	repo := "github.com/o/r"
	p, _ := l.ScopePath(repo)
	for _, raw := range []string{`{"schema_version":2}`, `{"skill_defaults":false}`, `{"schema_version":`} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		current, decodeErr := value.Object([]byte(raw))
		// A repair would make the proposed value valid. The actual current
		// revision must still be validated before intent or replacement writes.
		patch := value.Map{"schema_version": 1, "skill_defaults": value.Map{}, "validation": value.Map{"broad_location": "ci"}}
		if decodeErr != nil {
			current = value.Map{}
		}
		a := testAdmission("invalid", repo, current, patch)
		var writes int
		_, err := l.admit(context.Background(), a, func(string, any) error { writes++; return errors.New("unexpected admission write") })
		if decodeErr == nil {
			currentErr := l.validateAdmission(repo, "settings", current)
			if currentErr == nil || err == nil || err.Error() != currentErr.Error() {
				t.Fatal("matching revision did not reject actual current record", raw, err, currentErr)
			}
		} else if err == nil || strings.Contains(err.Error(), "configuration changed since") {
			t.Fatal("malformed JSON did not reach parser rejection", err)
		}
		if writes != 0 {
			t.Fatal("invalid current record wrote admission state", writes)
		}
		if _, err := l.AdmissionHistory(repo, "settings", a.ID); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid current record retained intent", err)
		}
		b, err := os.ReadFile(p)
		if err != nil || string(b) != raw {
			t.Fatal("damaged scope mutated", err)
		}
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	a := testAdmission("pending", repo, value.Map{}, value.Map{"validation": value.Map{"broad_location": "ci"}})
	_, _ = l.admit(context.Background(), a, func(p string, v any) error {
		if err := storage.Write(p, v); err != nil {
			return err
		}
		return errors.New("stopped after intent")
	})
	foreign := value.Map{"extensions": value.Map{"external": true}}
	if err := storage.Write(p, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Admit(context.Background(), a); err == nil {
		t.Fatal("pending admission overwrote foreign revision")
	}
	after, _ := storage.Read(p)
	if !value.Equal(after, foreign) {
		t.Fatal(after)
	}
}

func TestConfigurationAdmissionAppliedReceiptPreventsReplayAfterRestore(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := context.Background()
	repo := "github.com/o/r"
	a := testAdmission("historical", repo, value.Map{}, value.Map{"validation": value.Map{"broad_location": "ci"}})
	result, err := l.Admit(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := l.ScopePath(repo)
	if err = storage.Write(path, value.Map{}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.admit(ctx, a, func(string, any) error { t.Error("historical receipt replayed replacement"); return nil }); err == nil {
		t.Fatal("historical intent overwrote restored scope")
	}
	if err = storage.Write(value.String(result["receipt"]), value.Map{"version": 2}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Admit(ctx, a); err == nil {
		t.Fatal("newer receipt allowed replay")
	}
}
func TestConfigurationAdmissionUnknownFieldsAndCompactHistory(t *testing.T) {
	t.Parallel()
	l := loader(t)
	raw := value.Map{"extensions": value.Map{"foreign": "untouched private content"}}
	path, _ := l.ScopePath("")
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	a := testAdmission("compact", "", raw, value.Map{"validation": value.Map{"broad_location": "ci"}})
	if _, err := l.Admit(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	history, err := l.AdmissionHistory("", "settings", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := value.Canonical(history)
	if err != nil || strings.Contains(string(bytes), "untouched private content") {
		t.Fatal("history copied unrelated scope", string(bytes), err)
	}
	requestBytes, _ := value.Canonical(a)
	request, _ := value.Object(requestBytes)
	request["grant_permissions"] = true
	if _, err = DecodeAdmission(request); err == nil {
		t.Fatal("unknown admission field ignored")
	}
}

func TestConfigurationAdmissionRejectsEmptySourceProposalWithoutWrites(t *testing.T) {
	t.Parallel()
	l := loader(t)
	a := testAdmission("empty-source", "github.com/o/r", value.Map{}, value.Map{})
	a.Domain = "instruction-sources"
	writes := 0
	if _, err := l.admit(context.Background(), a, func(string, any) error { writes++; return nil }); err == nil || writes != 0 {
		t.Fatal("empty source envelope admitted", err, writes)
	}
	entries, err := os.ReadDir(l.Locations.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal("invalid proposal initialized private store", entries, err)
	}
	path, _ := l.admissionPath(a.Scope, a.Domain)
	if err := storage.Write(path, value.Map{}); err != nil {
		t.Fatal(err)
	}
	a.Patch = value.Map{"version": 1, "repository": a.Scope, "policy": nil}
	if _, err := l.Admit(context.Background(), a); err == nil {
		t.Fatal("persisted empty source record was treated as absence")
	}
	saved, _ := storage.Read(path)
	if len(saved) != 0 {
		t.Fatal("invalid existing source record replaced")
	}
}

func TestConfigurationProposalRejectsChangedInheritedScope(t *testing.T) {
	t.Parallel()
	l := loader(t)
	repo := "github.com/o/r"
	a, err := l.PrepareOptions("workflow", "Set the timeout", repo, "dk-workflows:dk-ci", value.Map{"timeout_seconds": 77})
	if err != nil {
		t.Fatal(err)
	}
	revisions, err := l.ScopeRevisions(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	path, _ := l.ScopePath("")
	if err = storage.Write(path, value.Map{"schema_version": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.AdmitProposal(t.Context(), a, revisions); err == nil || !strings.Contains(err.Error(), "governing configuration changed") {
		t.Fatal(err)
	}
	target, _ := l.ScopePath(repo)
	if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestLegacyProposalPreservesStoredAddresses(t *testing.T) {
	t.Parallel()
	const old = "dk-workflows:dk-issue-implementation-alternatives"
	const current = "dk-workflows:dk-issue-alternatives"
	const review = "dk-workflows:dk-pr-review"
	for _, duplicate := range []bool{false, true} {
		l := loader(t)
		path, _ := l.ScopePath("")
		entry := value.Map{"options": value.Map{"evaluation_prompt": "old"}}
		options := value.Map{"architecture": value.Map{"enabled": true}, "permissions": value.Map{"edit_architecture_decisions": false}}
		defaults := value.Map{old: entry, review: value.Map{"options": options}}
		if duplicate {
			defaults[current] = value.Clone(entry)
			options["alternatives"] = value.Clone(options["architecture"])
			value.Obj(options["permissions"])["edit_alternatives_decisions"] = false
		}
		original := value.Map{"schema_version": 1, "skill_defaults": defaults, "extensions": value.Map{"foreign": value.Map{"architecture": "opaque"}}}
		if err := storage.Write(path, original); err != nil {
			t.Fatal(err)
		}
		for skill, patch := range map[string]value.Map{current: {"evaluation_prompt": "updated"}, review: {"alternatives": value.Map{"enabled": false}, "permissions": value.Map{"edit_alternatives_decisions": true}}} {
			a, err := l.PrepareOptions("request", "Change the selected settings", "", skill, patch)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err = l.Admit(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			}
		}
		value.Obj(entry["options"])["evaluation_prompt"] = "updated"
		value.Obj(options["architecture"])["enabled"] = false
		value.Obj(options["permissions"])["edit_architecture_decisions"] = true
		if duplicate {
			defaults[current] = value.Clone(entry)
			options["alternatives"] = value.Clone(options["architecture"])
			value.Obj(options["permissions"])["edit_alternatives_decisions"] = true
		}
		if got, err := storage.Read(path); err != nil || !value.Equal(got, original) {
			t.Fatal(got, err)
		}
	}
}
