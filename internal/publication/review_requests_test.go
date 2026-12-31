package publication

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReviewRequestJournalReconcilesAttributedTimelineEffects(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	empty := value.Map{"users": []any{}, "teams": []any{}}
	reviewer := func(name string, id int) value.Map { return value.Map{"login": name, "id": id} }
	event := func(id, kind string, actor, reviewer int, created time.Time) value.Map {
		return value.Map{
			"id": id, "createdAt": created.UTC().Format(time.RFC3339), "pullRequest": value.Map{"url": pr},
			"actor": value.Map{"databaseId": actor}, "requestedReviewer": value.Map{"__typename": kind, "databaseId": reviewer},
		}
	}
	recent, older := time.Now().Add(time.Minute), time.Now().Add(-time.Hour)
	alice := event("new-alice", "User", 100, 200, recent)
	core := event("new-core", "Team", 100, 300, recent)
	oldAlice := event("old-alice", "User", 100, 200, older)
	for _, tc := range []struct {
		name                 string
		users, teams         []any
		expectedDispatch     value.Map
		before, after        []any
		changedBeforeSend    []any
		requested, remaining value.Map
		receipt              value.Map
	}{
		{
			name: "lost response after reviewer submits review", users: []any{"Alice"},
			expectedDispatch: value.Map{"reviewers": []any{"Alice"}, "team_reviewers": []any{}},
			before:           []any{oldAlice}, after: []any{oldAlice, alice}, requested: empty, remaining: empty,
			receipt: value.Map{"reviewers": value.Map{"alice": "new-alice"}},
		},
		{
			name: "team auto-assignment leaves a member in the live list", teams: []any{"Core"},
			expectedDispatch: value.Map{"reviewers": []any{}, "team_reviewers": []any{"Core"}},
			before:           []any{}, after: []any{core, event("assigned-member", "User", 100, 300, recent)}, requested: empty,
			remaining: value.Map{"users": []any{reviewer("member", 300)}, "teams": []any{}},
			receipt:   value.Map{"team_reviewers": value.Map{"core": "new-core"}},
		},
		{
			name: "mixed request retains preexisting users without renotifying", users: []any{"Alice"}, teams: []any{"core"},
			expectedDispatch: value.Map{"reviewers": []any{}, "team_reviewers": []any{"core"}},
			before:           []any{oldAlice}, after: []any{oldAlice, core},
			requested: value.Map{"users": []any{reviewer("alice", 200)}, "teams": []any{}},
			remaining: empty, receipt: value.Map{"team_reviewers": value.Map{"core": "new-core"}},
		},
		{
			name: "fully preexisting request skips notification", users: []any{"Alice"},
			requested: value.Map{"users": []any{reviewer("alice", 200)}, "teams": []any{}},
			receipt:   value.Map{},
		},
		{
			name: "historical baseline event cannot prove notification", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{oldAlice}, after: []any{oldAlice}, requested: empty, remaining: empty,
		},
		{
			name: "historical event first visible after preparation cannot prove notification", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{}, after: []any{oldAlice}, requested: empty, remaining: empty,
		},
		{
			name: "foreign actor even when the same recipient is pending", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{}, after: []any{event("foreign-actor", "User", 101, 200, recent)}, requested: empty,
			remaining: value.Map{"users": []any{reviewer("alice", 200)}, "teams": []any{}},
		},
		{
			name: "unavailable actor leaves even an otherwise matching request ambiguous", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{}, after: []any{alice, event("actor-unavailable", "User", 0, 200, recent)}, requested: empty, remaining: empty,
		},
		{
			name: "substituting an assigned member without a team event cannot prove the request", teams: []any{"core"},
			expectedDispatch: value.Map{"reviewers": []any{}, "team_reviewers": []any{"core"}},
			before:           []any{}, after: []any{event("same-numeric-id-other-type", "User", 100, 300, recent)}, requested: empty, remaining: empty,
		},
		{
			name: "multiple events attributable to the same recipient are ambiguous", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{}, after: []any{alice, event("another-alice", "User", 100, 200, recent)}, requested: empty, remaining: empty,
		},
		{
			name: "every new recipient requires a receipt", users: []any{"alice"}, teams: []any{"core"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{"core"}},
			before:           []any{}, after: []any{core}, requested: empty, remaining: empty,
		},
		{
			name: "changed timeline stops dispatch even when the current recipient list is unchanged", users: []any{"alice"},
			expectedDispatch: value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}},
			before:           []any{}, changedBeforeSend: []any{alice}, requested: empty,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			current, events := tc.requested, tc.before
			sends := 0
			j := journal(t)
			var operationPath string
			api := gitHubAPI(func(_ context.Context, method, path string, body value.Map) (any, error) {
				switch {
				case method == "POST" && path == "graphql":
					if tc.expectedDispatch == nil {
						t.Fatal("no-op should not need timeline evidence")
					}
					variables := value.Obj(body["variables"])
					if !strings.Contains(value.String(body["query"]), "REVIEW_REQUESTED_EVENT") ||
						variables["owner"] != "o" || variables["name"] != "r" || !value.Equal(variables["number"], 1) {
						t.Fatal("unscoped GraphQL read", body)
					}
					timeline := value.Map{"nodes": events, "pageInfo": value.Map{"hasNextPage": false}}
					pull := value.Map{"url": pr, "timelineItems": timeline}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": pull}}}, nil
				case method == "POST" && path == "repos/o/r/pulls/1/requested_reviewers":
					sends++
					op, err := j.Load(operationPath)
					if err != nil || op["status"] != "pending" || op["intent"] == nil || !value.Equal(body, tc.expectedDispatch) {
						t.Fatalf("send did not match its durable subset: %v %v %v", op, body, err)
					}
					current, events = tc.remaining, tc.after
					return nil, errors.New("lost response after GitHub accepted the request")
				case method != "GET":
					t.Fatalf("unexpected write %s %s", method, path)
				case path == "repos/o/r/pulls/1/requested_reviewers?per_page=100&page=1":
					return current, nil
				case path == "user":
					return value.Map{"id": 100, "login": "initiator"}, nil
				case path == "repos/o/r":
					return value.Map{"permissions": value.Map{"pull": true, "push": true}}, nil
				case path == "repos/o/r/pulls/1":
					return publicationPull(head, "title", ""), nil
				case path == "repos/o/r/collaborators/alice/permission" || path == "repos/o/r/collaborators/Alice/permission":
					return value.Map{"permission": "read", "user": reviewer("alice", 200)}, nil
				case path == "orgs/o/teams/core" || path == "orgs/o/teams/Core":
					return value.Map{"slug": "core", "id": 300}, nil
				case path == "orgs/o/teams/core/repos/o/r" || path == "orgs/o/teams/Core/repos/o/r":
					return nil, nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case path == "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				}
				t.Fatalf("unexpected GitHub action %s %s", method, path)
				return nil, nil
			})
			p := GitHubPublisher{API: api, Authorize: func(context.Context, string, value.Map) error { return nil }}
			raw := value.Map{"kind": "request-review", "pr": pr, "head": head, "publication_authority": value.Map{"run": "explicit"}}
			if tc.users != nil {
				raw["reviewers"] = tc.users
			}
			if tc.teams != nil {
				raw["team_reviewers"] = tc.teams
			}
			proof, err := p.ExplicitAccess(ctx, raw, false)
			if err != nil {
				t.Fatal(err)
			}
			raw["access_proof"], raw["actor_id"] = value.MustDigest(proof), proof["actor"]
			expected, approved, err := p.Prepare(ctx, raw)
			if err != nil {
				t.Fatal(err)
			}
			op, err := j.Prepare(ctx, "request-review", pr, expected, approved)
			if err != nil {
				t.Fatal(err)
			}
			operationPath = value.String(op["operation"])
			if tc.changedBeforeSend != nil {
				events = tc.changedBeforeSend
				if _, err = j.Execute(ctx, operationPath, p, false); err == nil || !strings.Contains(err.Error(), "timeline changed before dispatch") || sends != 0 {
					t.Fatalf("changed timeline reached a send: sends=%d, error=%v", sends, err)
				}
				return
			}
			_, err = j.Execute(ctx, operationPath, p, false)
			if tc.expectedDispatch == nil {
				if err != nil || sends != 0 {
					t.Fatalf("already satisfied request dispatched: sends=%d, error=%v", sends, err)
				}
			} else if sends != 1 || err == nil || !strings.Contains(err.Error(), "publication_uncertain") {
				t.Fatalf("expected durable uncertain send: sends=%d, error=%v", sends, err)
			}
			outcome, err := j.Execute(ctx, operationPath, p, true)
			if tc.receipt == nil {
				if err == nil || !strings.Contains(err.Error(), "publication_uncertain") || sends != 1 {
					t.Fatalf("unsafe reconciliation: result=%v, sends=%d, error=%v", outcome, sends, err)
				}
				return
			}
			receipt := value.Obj(outcome["receipt"])
			if err != nil || outcome["status"] != "verified" || !value.Equal(receipt["request_event_ids"], tc.receipt) {
				t.Fatalf("expected stable attributed receipt: result=%v, sends=%d, error=%v", outcome, sends, err)
			}
			if tc.name == "lost response after reviewer submits review" {
				later := event("later-request", "User", 100, 200, recent)
				events = []any{oldAlice, alice, later}
				reuse, err := j.Execute(ctx, operationPath, p, true)
				if err != nil || !value.Equal(reuse["receipt"], receipt) || sends != 1 {
					t.Fatalf("verified receipt did not survive unrelated rerequest: %v %v", reuse, err)
				}
				events = []any{oldAlice, later}
				if _, err = j.Execute(ctx, operationPath, p, true); err == nil || sends != 1 {
					t.Fatalf("reconciliation substituted another receipt: sends=%d error=%v", sends, err)
				}
			}
		})
	}
}
