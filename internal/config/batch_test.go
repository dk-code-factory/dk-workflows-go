package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Pinned tests/test_config_requests.py exercises each adapter through its
// existing consumer, including literal text and reset-to-absence semantics.
func TestDomainBatchAdapters(t *testing.T) {
	t.Parallel()
	const repo = "github.com/o/r"
	for _, scope := range []string{"user", "repo"} {
		t.Run(scope, func(t *testing.T) {
			l := loader(t)
			fixture := value.Map{
				"workflow":      value.Map{"extensions": value.Map{"keep": "literal"}},
				"rules":         value.Map{"rules": []any{value.Map{"id": "x", "text": "Keep this rule."}}, "conflicts": []any{}},
				"drafting":      value.Map{"pr_description": value.Map{"skill": "team:writer", "instructions": "Exact prompt.\n"}},
				"completion":    "Original completion prompt.\n",
				"commit-policy": value.Map{"prompt": "Keep independent commits."},
				"pr-size":       value.Map{"added_lines_threshold": 701},
			}
			var set, reset []any
			for _, domain := range settingsDomains {
				if domain == "ci-exceptions" {
					set = append(set, value.Map{"domain": domain, "scope": scope, "action": "add", "value": value.Map{"kind": "pipeline", "workflow": ".github/workflows/test.yml", "job": nil, "test": nil, "signature": nil, "reason": "Explicit exception."}})
				} else {
					set = append(set, value.Map{"domain": domain, "action": "set", "scope": scope, "value": fixture[domain]})
				}
				reset = append(reset, value.Map{"domain": domain, "action": "reset", "scope": scope})
			}
			apply := func(id string, ops []any) {
				t.Helper()
				a, err := l.PrepareBatch(id, "Apply reviewed settings", repo, "", ops)
				if err != nil {
					t.Fatal(err)
				}
				a, err = DecodeAdmission(value.Clone(a))
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if _, err = l.Admit(t.Context(), a); err != nil {
						t.Fatal(err)
					}
				}
			}
			apply("set", set)
			snapshot, err := l.DomainSnapshot(settingsDomains, repo, "")
			if err != nil {
				t.Fatal(err)
			}
			for domain, want := range fixture {
				got := value.Obj(value.Obj(snapshot[domain])[scope])["value"]
				if domain == "pr-size" {
					got = value.Obj(got)["pr_size"]
				}
				if !value.Equal(got, want) {
					t.Fatal(domain, got, want)
				}
			}
			for skill, key := range map[string]string{"dk-workflows:dk-pr-fix": "completion_instructions", "dk-workflows:dk-pr-split": "added_lines_threshold", "dk-workflows:dk-commit-split": "policy"} {
				got, err := l.Effective(skill, repo, "", nil)
				want := value.Map{"completion_instructions": fixture["completion"], "added_lines_threshold": 701, "policy": fixture["commit-policy"]}
				if err != nil || !value.Equal(got.Options[key], want[key]) {
					t.Fatal(skill, got.Options[key], err)
				}
			}
			apply("reset", reset)
			snapshot, err = l.DomainSnapshot(settingsDomains, repo, "")
			if err != nil {
				t.Fatal(err)
			}
			for domain, layers := range snapshot {
				if value.Obj(value.Obj(layers)[scope])["revision"] != "absent" {
					t.Fatal(domain, layers)
				}
			}
		})
	}
}

func TestDomainBatchInterruptedRecovery(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before second", "after first", "changed first", "changed second", "stale upstream"} {
		t.Run(mode, func(t *testing.T) {
			l := loader(t)
			ctx := t.Context()
			ops := []any{value.Map{"domain": "completion", "scope": "user", "action": "set", "value": "First prompt"}, value.Map{"domain": "pr-size", "scope": "repo", "action": "set", "value": value.Map{"added_lines_threshold": 700}}}
			a, err := l.PrepareBatch("id", "Configure both", "github.com/o/r", "github.com/up/r", ops)
			if err != nil {
				t.Fatal(err)
			}
			first, _ := l.domainPath("completion", "")
			second, _ := l.domainPath("pr-size", a.Scope)
			if mode == "stale upstream" {
				path, _ := l.domainPath("completion", a.Batch.Upstream)
				if err := storage.Atomic(path, []byte("Updated")); err != nil {
					t.Fatal(err)
				}
				if _, err = l.Admit(ctx, a); err == nil {
					t.Fatal("ignored changed governing scope")
				}
				if _, err = os.Stat(first); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("partial write", err)
				}
				return
			}
			root, _ := l.Locations.Path("tasks")
			path, _ := l.ScopePath(a.Scope)
			history := filepath.Join(root, "configuration-history", "admissions", value.MustDigest(path), a.ID+".json")
			stop := errors.New("interrupted")
			release, err := configlayout.Write(ctx, l.Locations)
			if err != nil {
				t.Fatal(err)
			}
			_, err = l.admitBatch(ctx, a, history, nil, func(path string, data []byte) error {
				if path == second {
					return stop
				}
				if err := writeDomain(path, data); err != nil {
					return err
				}
				if mode == "after first" {
					return stop
				}
				return nil
			})
			release()
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
			original, err := os.Stat(first)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.Admit(ctx, testAdmission("other", "", value.Map{}, value.Map{"schema_version": 1})); err == nil {
				t.Fatal("conflicting write allowed")
			}
			if mode == "changed first" {
				if err = storage.Atomic(first, []byte("external change")); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "changed second" {
				if err = storage.Atomic(second, []byte("{}")); err != nil {
					t.Fatal(err)
				}
			}
			reopened := Loader{Locations: l.Locations}
			_, err = reopened.Admit(ctx, a)
			if mode == "changed first" || mode == "changed second" {
				if err == nil {
					t.Fatal("unexpected external write ignored")
				}
				if mode == "changed first" {
					if _, err = os.Stat(second); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("second store changed", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			current, err := os.Stat(first)
			if err != nil || !os.SameFile(current, original) {
				t.Fatal("first write repeated", err)
			}
			if _, err = os.Stat(second); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDomainBatchRejectsUnsafeOperations(t *testing.T) {
	t.Parallel()
	l := loader(t)
	op := value.Map{"domain": "completion", "action": "set", "scope": "user", "value": "Keep this"}
	for _, change := range []value.Map{{"domain": "unknown"}, {"scope": "upstream"}, {"path": "/tmp/foreign"}, {"action": "reset"}, {"value": " "}, {"domain": "rules"}, {"domain": "drafting", "value": value.Map{"pr_description": false}}, {"domain": "pr-size", "value": value.Map{"added_lines_threshold": 0}}, {"domain": "commit-policy", "value": value.Map{"prompt": "text", "extra": true}}} {
		if _, err := l.PrepareBatch("id", "Change configuration", "", "", []any{value.Merge(op, change)}); err == nil {
			t.Fatal(change)
		}
	}
	if _, err := l.PrepareBatch("id", "Configure twice", "", "", []any{op, op}); err == nil {
		t.Fatal("duplicate target")
	}
}

func TestDomainBatchSparseWorkflowHistory(t *testing.T) {
	t.Parallel()
	l := loader(t)
	path, _ := l.ScopePath("")
	original := value.Map{"extensions": value.Map{"untouched": "private sibling", "changed": "old", "deleted": value.Map{"nested": "value"}}}
	if err := storage.Write(path, original); err != nil {
		t.Fatal(err)
	}
	after := value.Map{"extensions": value.Map{"untouched": "private sibling", "changed": "new", "deleted": value.Map{}}}
	a, err := l.PrepareBatch("update", "Update selected extensions", "", "", []any{value.Map{"domain": "workflow", "scope": "user", "action": "set", "value": after}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	history, err := l.AdmissionHistory("", "settings", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := value.Canonical(history)
	if strings.Contains(string(data), "private sibling") {
		t.Fatal("unrelated value copied to history")
	}
	if got, err := storage.Read(path); err != nil || !value.Equal(got, after) {
		t.Fatal(got, err)
	}
}

func TestDomainBatchPartialResetAndContext(t *testing.T) {
	t.Parallel()
	l := loader(t)
	repo := "github.com/o/r"
	path, err := l.domainPath("pr-size", repo)
	if err != nil {
		t.Fatal(err)
	}
	saved := value.Map{"identity": domainIdentity(repo), "schema_version": 1, "pr_size": value.Map{"added_lines_threshold": 777, "split_related": "manual"}}
	if err = storage.Write(path, saved); err != nil {
		t.Fatal(err)
	}
	op := value.Map{"domain": "pr-size", "scope": "repo", "action": "reset", "keys": []any{"added_lines_threshold"}}
	a, err := l.PrepareBatch("size", "Restore the threshold", repo, "", []any{op})
	if err != nil {
		t.Fatal(err)
	}
	if l.CheckAdmissionContext(a, "github.com/other/r", "", t.TempDir()) == nil || l.CheckAdmissionContext(a, repo, "", filepath.Dir(path)) == nil {
		t.Fatal("invalid context accepted")
	}
	if err = l.CheckAdmissionContext(a, repo, "", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	delete(value.Obj(saved["pr_size"]), "added_lines_threshold")
	if got, err := storage.Read(path); err != nil || !value.Equal(got, saved) {
		t.Fatal(got, err)
	}
}
