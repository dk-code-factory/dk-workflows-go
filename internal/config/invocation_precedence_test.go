package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func writeInvocationScope(t *testing.T, l Loader, scope string, settings value.Map) {
	t.Helper()
	path, err := l.ScopePath(scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, settings); err != nil {
		t.Fatal(err)
	}
}

func TestConfiguredOptionsRetainScopedPrecedence(t *testing.T) {
	t.Parallel()
	l := loader(t)
	skill, repo := "dk-workflows:dk-pr-fix", "github.com/o/r"
	writeInvocationScope(t, l, "", value.Map{"skill_defaults": value.Map{skill: value.Map{"options": value.Map{
		"finalizers": []any{}, "limits": value.Map{"review_cycles": 5},
	}}}})
	writeInvocationScope(t, l, repo, value.Map{"processes": value.Map{"pr-fix": value.Map{
		"finalizers": []any{"dk-workflows:dk-ci"}, "limits": value.Map{"review_cycles": 1},
	}}})
	for _, local := range []value.Map{nil, {"finalizers": []any{}, "limits": value.Map{"review_cycles": 2}}} {
		invocation, err := ParseInvocation(value.Map{"skill": skill, "options": localOptions(local)})
		if err != nil {
			t.Fatal(err)
		}
		configured, err := l.Configured(invocation, repo, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.Effective(skill, repo, "", configured.Options)
		if err != nil {
			t.Fatal(err)
		}
		cycles, finals := 1, 1
		if local != nil {
			cycles, finals = 2, 0
		}
		if value.Int(value.Obj(got.Options["limits"])["review_cycles"]) != cycles || len(value.List(got.Options["finalizers"])) != finals {
			t.Fatal("configured invocation changed scope precedence", got)
		}
	}
}

func localOptions(m value.Map) value.Map {
	if m == nil {
		return value.Map{}
	}
	return m
}

func TestConfiguredRequiredDistinguishesOmittedAndExplicit(t *testing.T) {
	t.Parallel()
	for _, inherited := range []bool{false, true} {
		for _, explicit := range []any{nil, false, true} {
			l := loader(t)
			writeInvocationScope(t, l, "", value.Map{"skill_defaults": value.Map{"test:review": value.Map{"required": inherited}}})
			raw := value.Map{"skill": "test:review"}
			want := inherited
			if explicit != nil {
				raw["required"] = explicit
				want = explicit.(bool)
			}
			invocation, err := ParseInvocation(raw)
			if err != nil {
				t.Fatal(err)
			}
			got, err := l.Configured(invocation, "github.com/o/r", "")
			if err != nil || got.Required != want {
				t.Fatal(inherited, explicit, got, err)
			}
			// Reconfiguration must not change an already resolved required choice.
			again, err := l.Configured(got, "github.com/o/r", "")
			if err != nil || again.Required != want {
				t.Fatal(again, err)
			}
		}
	}
}

func TestConfiguredPoliciesReplaceAcrossScopes(t *testing.T) {
	t.Parallel()
	l := loader(t)
	skill, repo, upstream := "dk-workflows:dk-commit-split", "github.com/o/r", "github.com/up/r"
	prompt := value.Map{"prompt": "Keep independent changes separate"}
	provider := value.Map{"skill": "test:policy", "instructions": "Choose boundaries", "agent": value.Map{"model": "inherited"}}
	replacement := value.Map{"skill": "test:replacement"}
	writeInvocationScope(t, l, "", value.Map{"skill_defaults": value.Map{skill: value.Map{"options": value.Map{"policy": prompt}}}})
	writeInvocationScope(t, l, upstream, value.Map{"skill_defaults": value.Map{skill: value.Map{"options": value.Map{"policy": provider}}}})
	writeInvocationScope(t, l, repo, value.Map{"skill_defaults": value.Map{skill: value.Map{"options": value.Map{"policy": replacement}}}})
	for _, test := range []struct {
		repository, upstream string
		local                value.Map
		want                 any
	}{
		{"", "", nil, prompt}, {"", upstream, nil, provider}, {repo, upstream, nil, replacement},
		{repo, upstream, value.Map{"policy": prompt}, prompt}, {repo, upstream, value.Map{"policy": nil}, nil},
	} {
		invocation, err := ParseInvocation(value.Map{"skill": skill, "options": localOptions(test.local)})
		if err != nil {
			t.Fatal(err)
		}
		configured, err := l.Configured(invocation, test.repository, test.upstream)
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.Effective(skill, test.repository, test.upstream, configured.Options)
		if err != nil || !value.Equal(got.Options["policy"], test.want) {
			t.Fatal(got, err, test.want)
		}
	}
}
