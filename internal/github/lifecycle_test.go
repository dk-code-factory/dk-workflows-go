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
	for _, event := range []string{"closed", "merged", "head", "base", "target", "deleted", "unavailable", "missing lifecycle", "draft", "empty ref", "identity"} {
		for _, selected := range []bool{false, true} {
			name := "source-local"
			if selected {
				name = "all-pins"
			}
			t.Run(event+"/"+name, func(t *testing.T) {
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
							case "identity":
								value.Obj(p["head"])["ref"] = "replacement"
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
					if event == "empty ref" {
						return value.Map{}, nil
					}
					return value.Map{"object": value.Map{"sha": "head"}}, nil
				})
				_, err := ObserveSelectedLifecycle(context.Background(), api, "github.com/o/r", "https://github.com/o/r/pull/1", selected, selected, selected)
				if !selected && (event == "head" || event == "base" || event == "target") {
					if err != nil {
						t.Fatal("unselected version movement blocked observation", err)
					}
					return
				}
				var disposition *LifecycleError
				if !errors.As(err, &disposition) || disposition.Code == "" || disposition.Recovery == "" {
					t.Fatal("accepted lifecycle race/uncertainty", err)
				}
			})
		}
	}
}

func TestLifecycleErrorRendersAndUnwrapsCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("fixture transport returned 503")
	err := lifecycleError("lifecycle_unavailable", "retry observation", cause)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), cause.Error()) || !strings.Contains(err.Error(), "lifecycle_unavailable: retry observation") {
		t.Fatal("lost rendered or structured cause", err)
	}
}

func TestLifecycleObservationPreservesFetchFailureCause(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct{ name, cause string }{
		{"identity", "GitHub PR identity disagrees with requested subject"},
		{"malformed", "incomplete or conflicting PR repository identity"},
		{"transport", "fixture transport returned 503"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			cause := errors.New(failure.cause)
			api := apiFunc(func(context.Context, string, string, value.Map) (any, error) {
				if failure.name == "transport" {
					return nil, cause
				}
				pull := lifecyclePull()
				if failure.name == "identity" {
					pull["number"] = 999
				} else {
					delete(pull, "base")
				}
				return pull, nil
			})
			_, err := ObserveLifecycle(context.Background(), api, "github.com/o/r", "https://github.com/o/r/pull/1")
			if err == nil || !strings.Contains(err.Error(), failure.cause) || failure.name == "transport" && !errors.Is(err, cause) {
				t.Fatal("observation hid original failure", err)
			}
		})
	}
}
