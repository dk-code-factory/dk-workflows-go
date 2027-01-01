package ci

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestObservationMetadata(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	const pr = "https://github.com/o/r/pull/1"
	const repo = "github.com/o/r"
	wrong := func() (github.LifecyclePin, error) { return github.LifecyclePin{Pull: github.Pull{URL: pr + "0"}}, nil }
	if _, err := ReadMetadata(loc, "", repo, pr, false, wrong); err == nil {
		t.Fatal("substituted PR")
	}
	_, err := ReadMetadata(loc, "", repo, pr, false, func() (github.LifecyclePin, error) {
		called := false
		_, err := ReadMetadata(loc, "", repo, "https://github.com/O/R/pull/01", false, func() (github.LifecyclePin, error) { called = true; return wrong() })
		if err == nil || called {
			t.Fatal("concurrent alias admitted")
		}
		return github.LifecyclePin{Pull: github.Pull{URL: pr}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
