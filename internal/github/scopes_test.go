package github

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSettingsChain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const base = "github.com/o/r"
	const fork = "github.com/guest/r"
	const pr = "https://github.com/o/r/pull/1"
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, init := range []bool{false, true} {
		if init {
			git("init")
		}
		chain, err := ResolveSettingsChain(ctx, dir, "", "", "", false)
		if err != nil || chain.Repository != "path:"+dir || chain.Upstream != "" {
			t.Fatal(chain, err)
		}
	}
	git("remote", "add", "origin", "git@GitHub.com:Guest/R.git")
	git("remote", "add", "upstream", "https://github.com/O/R.git")
	chain, err := ResolveSettingsChain(ctx, dir, "", "", "", false)
	if err != nil || chain.Source != "upstream" {
		t.Fatal(chain, err)
	}
	for scope, want := range map[string][]string{"effective": {fork, base, "user"}, "user": {"user"}, "repo": {fork}} {
		keys, err := chain.Keys(scope)
		if err != nil || !value.Equal(keys, want) {
			t.Fatal(keys, err)
		}
	}
	if _, err = chain.Keys("other"); err == nil {
		t.Fatal("invalid scope")
	}
	git("remote", "set-url", "upstream", "https://github.com/guest/r")
	chain, err = ResolveSettingsChain(ctx, dir, "", "", "", true)
	if err != nil || chain.Repository != fork || chain.Upstream != "" || chain.Source != "offline" {
		t.Fatal(chain, err)
	}
	if _, err = ResolveSettingsChain(ctx, dir, "", pr, "", true); err == nil {
		t.Fatal("offline PR used ambient checkout")
	}
	if _, err = ResolveSettingsChain(ctx, dir, "", pr, fork, false); err == nil {
		t.Fatal("supplied parent replaced PR metadata")
	}
	for _, mode := range []string{"same", "cross", "deleted", "wrong base", "unavailable"} {
		api := suggestionFixtureAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
			if method != "GET" || path != "repos/o/r/pulls/1" {
				t.Fatal(method, path)
			}
			pull := lifecyclePull()
			switch mode {
			case "cross":
				value.Obj(pull["head"])["repo"] = value.Map{"full_name": "Guest/R"}
			case "deleted":
				value.Obj(pull["head"])["repo"] = nil
			case "wrong base":
				value.Obj(pull["base"])["repo"] = value.Map{"full_name": "other/r"}
			case "unavailable":
				return nil, errors.New("denied")
			}
			return pull, nil
		})
		got, err := liveSettingsChain(ctx, api, base, pr)
		switch mode {
		case "same":
			if err != nil || got.Repository != base || got.Upstream != "" {
				t.Fatal(mode, got, err)
			}
		case "cross":
			if err != nil || got.Repository != fork || got.Upstream != base {
				t.Fatal(mode, got, err)
			}
		default:
			if err == nil {
				t.Fatal(mode, got)
			}
		}
	}
}

func TestSettingsParent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fork", "unavailable", "unknown", "not fork", "self", "redirected", "invalid"} {
		api := suggestionFixtureAPI(func(ctx context.Context, method, path string, _ value.Map) (any, error) {
			if _, ok := ctx.Deadline(); !ok || method != "GET" || path != "repos/o/r" {
				t.Fatal(method, path)
			}
			data := value.Map{"full_name": "O/R", "fork": true, "parent": value.Map{"full_name": "Parent/R"}}
			switch mode {
			case "unavailable":
				return nil, errors.New("unavailable")
			case "unknown":
				delete(data, "fork")
			case "not fork":
				data["fork"] = false
			case "self":
				value.Obj(data["parent"])["full_name"] = "o/r"
			case "redirected":
				data["full_name"] = "other/r"
			case "invalid":
				value.Obj(data["parent"])["full_name"] = "../r"
			}
			return data, nil
		})
		got, err := liveSettingsChain(t.Context(), api, "github.com/o/r", "")
		switch mode {
		case "self", "redirected", "invalid":
			if err == nil {
				t.Fatal(mode, got)
			}
		case "fork":
			if err != nil || got.Upstream != "github.com/parent/r" {
				t.Fatal(got, err)
			}
		default:
			if err != nil || got.Upstream != "" || got.Repository != "github.com/o/r" {
				t.Fatal(got, err)
			}
		}
	}
}
