package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDeniedCIObservation(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	const pr = "https://github.com/o/r/pull/1"
	const repository = "github.com/o/r"
	old, err := ci.Open(loc, dir, pr, head, ci.Options{Timeout: time.Minute, Clock: func() time.Time { return time.Unix(1000, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	metadata, checks := 0, 0
	deny := "metadata"
	api := decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal(method)
		}
		switch {
		case path == "repos/o/r/pulls/1":
			metadata++
			if deny == "metadata" {
				return nil, github.ErrAccessDenied
			}
			return handlerPull(head), nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case strings.Contains(path, "/check-runs?"):
			checks++
			if deny == "checks" {
				return nil, github.ErrAccessDenied
			}
			return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": head, "name": "test", "status": "in_progress"}}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		}
		return nil, fmt.Errorf("unexpected path %s", path)
	})
	wait := func(retry bool) (value.Map, error) {
		r := Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: repository}, Locations: loc, Directory: dir, Repository: repository, PR: pr, API: api}
		return r.WaitCI(t.Context(), head, "", nil, retry, nil)
	}
	if _, err = wait(false); !errors.Is(err, github.ErrAccessDenied) {
		t.Fatal(err)
	}
	deny = "checks"
	if _, err = wait(false); err == nil || metadata != 1 {
		t.Fatal(err, metadata)
	}
	if _, err = wait(true); !errors.Is(err, github.ErrAccessDenied) {
		t.Fatal(err)
	}
	deny = ""
	if _, err = wait(false); err == nil || checks != 1 {
		t.Fatal(err, checks)
	}
	report, err := wait(true)
	if err == nil || report["result"] != "timeout" || checks != 2 || !value.Equal(value.Obj(report["observation"])["deadline"], 1060.0) {
		t.Fatal(report, err, checks)
	}
}
