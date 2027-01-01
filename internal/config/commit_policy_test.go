package config

import (
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitPolicyScope(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo, upstream = "github.com/o/r", "github.com/base/r"
	check := func(scope string, local value.Map, source string, policy any, file string) {
		t.Helper()
		got, err := l.CommitPolicy(repo, upstream, scope, local)
		want := value.Map{"source": source, "value": policy}
		if file != "" {
			want["file"] = file
		}
		if err != nil || !value.Equal(got, want) {
			t.Fatalf("got %v, %v want %v", got, err, want)
		}
	}
	save := func(owner string, v value.Map) string {
		t.Helper()
		path, err := l.domainPath("commit-policy", owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := storage.Write(path, v); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check("effective", nil, "default", nil, "")
	personal := value.Map{"prompt": "One topic."}
	userPath := save("", personal)
	check("effective", nil, "user", personal, userPath)
	check("repo", nil, "default", nil, "")
	provider := value.Map{"skill": "team:policy", "options": value.Map{"style": "brief"}}
	upstreamPath := save(upstream, provider)
	check("effective", nil, domainIdentity(upstream), provider, upstreamPath)
	local := value.Map{"prompt": "Use examples."}
	repoPath := save(repo, local)
	check("effective", nil, domainIdentity(repo), local, repoPath)
	check("user", nil, "user", personal, userPath)
	shared, err := l.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	set := func(v any) {
		t.Helper()
		if err := storage.Write(shared, value.Map{"schema_version": 1, "skill_defaults": value.Map{CommitPolicySkill: value.Map{"options": value.Map{"policy": v}}}}); err != nil {
			t.Fatal(err)
		}
	}
	set(provider)
	check("effective", nil, "skill-configuration", provider, shared)
	check("repo", nil, domainIdentity(repo), local, repoPath)
	set(nil)
	check("effective", nil, "skill-configuration", nil, shared)
	check("effective", value.Map{"policy": personal}, "invocation", personal, "")
	check("effective", value.Map{"policy": nil}, "invocation", nil, "")
	for _, scope := range []string{"user", "repo", "bad"} {
		if _, err := l.CommitPolicy(repo, upstream, scope, value.Map{}); err == nil {
			t.Fatal("accepted", scope)
		}
	}
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	check("effective", nil, domainIdentity(repo), local, repoPath)
	save(repo, value.Map{"prompt": "invalid", "skill": "team:policy"})
	for _, scope := range []string{"repo", "effective"} {
		if _, err := l.CommitPolicy(repo, upstream, scope, nil); err == nil {
			t.Fatal("malformed policy", scope)
		}
	}
	check("user", nil, "user", personal, userPath)
}
