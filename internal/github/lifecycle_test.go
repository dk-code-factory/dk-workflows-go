package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func lifecyclePull() value.Map {
	return value.Map{"number": 1, "html_url": "https://github.com/o/r/pull/1", "state": "open", "draft": true, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
}

func TestLifecycleObservationRejectsMidSnapshotChangesAndUnknownState(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"closed", "merged", "head", "base", "target", "deleted", "unavailable", "missing lifecycle", "draft"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			reads := 0
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					t.Fatal("observer mutated GitHub")
				}
				if path == "repos/o/r/pulls/1" {
					reads++
					p := lifecyclePull()
					if reads == 2 {
						switch event {
						case "closed":
							p["state"] = "closed"
						case "merged":
							p["state"], p["merged"] = "closed", true
						case "head":
							value.Obj(p["head"])["sha"] = "external"
						case "base":
							value.Obj(p["base"])["sha"] = "external"
						case "draft":
							p["draft"] = false
						case "missing lifecycle":
							delete(p, "merged")
						}
					}
					return p, nil
				}
				if strings.HasSuffix(path, "/main") {
					if event == "target" && reads == 2 {
						return value.Map{"object": value.Map{"sha": "external"}}, nil
					}
					return value.Map{"object": value.Map{"sha": "base"}}, nil
				}
				if event == "deleted" || event == "unavailable" {
					return nil, errors.New("hidden or missing resource")
				}
				return value.Map{"object": value.Map{"sha": "head"}}, nil
			})
			_, err := ObserveLifecycle(context.Background(), api, "github.com/o/r", "https://github.com/o/r/pull/1")
			var disposition *LifecycleError
			if !errors.As(err, &disposition) || disposition.Code == "" || disposition.Recovery == "" {
				t.Fatal("accepted lifecycle race/uncertainty", err)
			}
		})
	}
}
