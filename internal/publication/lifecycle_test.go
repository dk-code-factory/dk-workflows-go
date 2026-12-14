package publication

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPublicationLifecycleRacesRetainEffectAndNeverResend(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"head", "base", "target", "closed", "merged", "deleted", "permission", "unavailable"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const pr = "https://github.com/o/r/pull/1"
			head, title, changed, sends := strings.Repeat("a", 40), "before", false, 0
			api := gitHubAPI(func(_ context.Context, method, path string, fields value.Map) (any, error) {
				if changed && event == "unavailable" {
					return nil, errors.New("GitHub unavailable")
				}
				if method == "PATCH" {
					sends++
					title, changed = value.String(fields["title"]), true
				}
				currentHead := head
				if changed && event == "head" {
					currentHead = strings.Repeat("c", 40)
				}
				if strings.Contains(path, "/git/ref/heads/") {
					if strings.HasSuffix(path, "/topic") {
						if changed && event == "deleted" {
							return nil, errors.New("branch missing or hidden")
						}
						return value.Map{"object": value.Map{"sha": currentHead}}, nil
					}
					target := strings.Repeat("b", 40)
					if changed && event == "target" {
						target = strings.Repeat("e", 40)
					}
					return value.Map{"object": value.Map{"sha": target}}, nil
				}
				p := publicationPull(currentHead, title, "body")
				if changed {
					switch event {
					case "base":
						value.Obj(p["base"])["sha"] = strings.Repeat("d", 40)
					case "closed":
						p["state"] = "closed"
					case "merged":
						p["state"], p["merged"] = "closed", true
					}
				}
				return p, nil
			})
			publisher := GitHubPublisher{API: api, Authorize: func(context.Context, string, value.Map) error {
				if changed && event == "permission" {
					return errors.New("current permission withdrawn")
				}
				return nil
			}}
			expected, approved, err := publisher.Prepare(ctx, value.Map{"kind": "edit-pr", "pr": pr, "head": head, "fields": value.Map{"title": "after"}})
			if err != nil {
				t.Fatal(err)
			}
			j := journal(t)
			prepared, err := j.Prepare(ctx, "edit-pr", pr, expected, approved)
			if err != nil {
				t.Fatal(err)
			}
			path := value.String(prepared["operation"])
			if _, err = j.Execute(ctx, path, publisher, false); err == nil || sends != 1 {
				t.Fatal("race accepted", err, sends)
			}
			retained, err := j.Load(path)
			if err != nil || retained["intent"] == nil {
				t.Fatal(retained, err)
			}
			if event != "unavailable" {
				var race *github.LifecycleError
				_, err = j.Execute(ctx, path, publisher, true)
				if !errors.As(err, &race) || race.Code != "publication_residual_race" || retained["receipt"] == nil {
					t.Fatal("lost explicit residual race/effect receipt", retained, err)
				}
			}
			// Reopen the journal in a fresh session. Reads can reconcile the effect
			// after transient API loss, but no recovery path sends another PATCH.
			j = Journal{Root: j.Root}
			if event == "unavailable" {
				changed = false
			}
			_, err = j.Execute(ctx, path, publisher, true)
			if sends != 1 || event == "unavailable" && err != nil {
				t.Fatal("reconciliation replayed or lost effect", err, sends)
			}
			final, err := storage.Read(path)
			if err != nil || !value.Equal(final["request"], retained["request"]) || !value.Equal(final["intent"], retained["intent"]) {
				t.Fatal("original authorization/intent changed", err)
			}
		})
	}
}

func TestPublicationSendRechecksAfterDurableIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	sends := 0
	closed := false
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error { return nil }, API: gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			sends++
			return nil, errors.New("unexpected mutation")
		}
		if strings.Contains(path, "/git/ref/heads/") {
			sha := head
			if strings.HasSuffix(path, "/main") {
				sha = strings.Repeat("b", 40)
			}
			return value.Map{"object": value.Map{"sha": sha}}, nil
		}
		pull := publicationPull(head, "before", "body")
		if closed {
			pull["state"] = "closed"
		}
		return pull, nil
	})}
	expected, approved, err := p.Prepare(ctx, value.Map{"kind": "edit-pr", "pr": pr, "head": head, "fields": value.Map{"title": "after"}})
	if err != nil {
		t.Fatal(err)
	}
	j := journal(t)
	prepared, err := j.Prepare(ctx, "edit-pr", pr, expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := j.Load(value.String(prepared["operation"]))
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Check(ctx, operation, false); err != nil {
		t.Fatal(err)
	}
	closed = true
	if _, err = p.Send(ctx, operation); err == nil || sends != 0 {
		t.Fatal("send bypassed lifecycle admission", err, sends)
	}
}
