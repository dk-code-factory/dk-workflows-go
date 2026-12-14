package config

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationPrecedenceConstraintsAndSelectiveFreshness(t *testing.T) {
	t.Parallel()
	l := loader(t)
	write := func(scope string, options value.Map) string {
		t.Helper()
		path, err := l.ScopePath(scope)
		if err != nil {
			t.Fatal(err)
		}
		if err = storage.Write(path, value.Map{"validation": options}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p, err := l.Validation("repo", "upstream", nil)
	if err != nil || p.BroadLocation != "ci" || p.Provenance != "default:validation" {
		t.Fatal(p, err)
	}
	user := write("", value.Map{"broad_location": "local", "constraints": []any{"no_local_broad"}})
	up := write("upstream", value.Map{"broad_location": "ci"})
	p, err = l.Validation("repo", "upstream", nil)
	if err != nil || p.Provenance != up || p.BroadLocation != "ci" || len(p.Constraints) != 1 || p.Constraints[0].Source != user {
		t.Fatal(p, err)
	}
	repo := write("repo", value.Map{"broad_location": "local"})
	p, err = l.Validation("repo", "upstream", nil)
	if err != nil || p.Provenance != repo || p.BroadLocation != "local" {
		t.Fatal(p, err)
	}
	own := &ValidationOptions{BroadLocation: "ci"}
	p, err = l.Validation("repo", "upstream", own)
	if err != nil || p.Provenance != "invocation" || p.BroadLocation != "ci" || len(p.Constraints) != 1 {
		t.Fatal(p, err)
	}
	raw := value.Clone(p)
	reopened, err := DecodeValidationProfile(raw)
	if err != nil || !value.Equal(p, reopened) {
		t.Fatal(reopened, err)
	}
	path, _ := l.ScopePath("repo")
	if err = storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}, "extensions": value.Map{"unrelated": "changed"}}); err != nil {
		t.Fatal(err)
	}
	if err = l.CheckValidation(reopened, own); err != nil {
		t.Fatal("unrelated setting invalidated profile", err)
	}
	write("repo", value.Map{"broad_location": "ci"})
	if err = l.CheckValidation(reopened, own); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("consumed governing policy was not invalidated", err)
	}
	if !value.Equal(p, reopened) {
		t.Fatal("freshness check replaced accepted profile")
	}
}

func TestValidationRejectsMalformedAndUnsupportedPolicy(t *testing.T) {
	t.Parallel()
	for _, raw := range []any{nil, "local", value.Map{"targeted_tests": []any{}}, value.Map{"targeted_tests": []any{value.Map{"path": "x_test.go", "name": "TestX", "unknown": true}}}, value.Map{"broad_location": "other"}, value.Map{"broad_location": nil}, value.Map{"broad_location": ""}, value.Map{"constraints": nil}, value.Map{"constraints": []any{"allow_shell"}}, value.Map{"constraints": []any{"no_local_broad", "no_local_broad"}}, value.Map{"unknown": true}} {
		if _, err := DecodeValidation(raw); err == nil {
			t.Fatalf("admitted malformed policy: %#v", raw)
		}
	}
	l := loader(t)
	path, _ := l.ScopePath("")
	if err := storage.Write(path, value.Map{"validation": value.Map{"broad_location": "maybe"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Validation("", "", nil); err == nil {
		t.Fatal("damaged scope fell back to CI")
	}
	p, err := loader(t).Validation("", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(value.Map){func(m value.Map) { m["version"] = 2 }, func(m value.Map) { delete(m, "references") }, func(m value.Map) { m["extra"] = true }, func(m value.Map) { m["provenance"] = "unknown" }} {
		raw := value.Clone(p).(value.Map)
		mutate(raw)
		if _, err := DecodeValidationProfile(raw); err == nil {
			t.Fatal("accepted damaged retained profile", raw)
		}
	}
}

func TestValidationCanonicalScopeAliasesShareOneReference(t *testing.T) {
	t.Parallel()
	p, err := loader(t).Validation("github.com/o/r", "GITHUB.COM/O/R", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Validate(); err != nil {
		t.Fatal("canonical scope aliases damaged profile", err)
	}
	if len(p.References) != 4 {
		t.Fatal("duplicate consumed scope reference", p.References)
	}
}
