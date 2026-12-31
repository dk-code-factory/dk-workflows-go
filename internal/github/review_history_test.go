package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReviewCommitAncestry(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"merge", "cycle", "duplicate", "disconnected", "unstable", "head", "target", "short"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			a, b, x, h, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
			p := Pull{Host: "github.com", Repository: "o/r", URL: "https://github.com/o/r/pull/2", Number: 2, Head: h, Base: base, BaseTip: base, BaseRef: "main"}
			row := func(id string, parents ...string) value.Map {
				list := []any{}
				for _, parent := range parents {
					list = append(list, value.Map{"sha": parent})
				}
				return value.Map{"sha": id, "parents": list}
			}
			reads := 0
			api := apiFunc(func(ctx context.Context, m, path string, _ value.Map) (any, error) {
				if m != "GET" {
					return nil, fmt.Errorf("unexpected write")
				}
				switch path {
				case "repos/o/r/pulls/2":
					head := h
					if mode == "head" && reads > 0 {
						head = b
					}
					return value.Map{"html_url": p.URL, "number": p.Number, "user": value.Map{"id": 1}, "commits": 4, "base": value.Map{"sha": base, "ref": "main", "repo": value.Map{"full_name": "o/r"}}, "head": value.Map{"sha": head}}, nil
				case "repos/o/r/git/ref/heads/main":
					tip := base
					if mode == "target" && reads > 0 {
						tip = a
					}
					return value.Map{"object": value.Map{"sha": tip}}, nil
				case "repos/o/r/pulls/2/commits?per_page=100&page=1":
					reads++
					rows := []any{row(a, base), row(x, a), row(b, a), row(h, b, x)}
					switch mode {
					case "cycle":
						rows[0] = row(a, h)
					case "duplicate":
						rows[2] = rows[0]
					case "disconnected":
						rows[3] = row(h, b)
					case "unstable":
						if reads%2 == 0 {
							rows[2] = row(b, x)
						}
					case "short":
						rows = rows[1:]
					}
					return rows, nil
				}
				return nil, fmt.Errorf("unexpected endpoint %s", path)
			})
			history, err := ReviewCommits(t.Context(), api, p, "", []string{a, b, h, base})
			if mode != "merge" {
				if err == nil {
					t.Fatal(history)
				}
				return
			}
			if err != nil || reads != 2 || history.Mode != "github" || !value.Equal(history.NewCommits, value.Map{a: 3, b: 2, h: 0}) {
				t.Fatal(history, reads, err)
			}
		})
	}
}

func TestLocalReviewHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		data, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q")
	commit := func() string {
		git("-c", "user.name=Fixture", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "sample")
		return git("rev-parse", "HEAD")
	}
	target, first, head := commit(), commit(), commit()
	p := Pull{Head: head, BaseTip: target, BaseRef: "main"}
	rows := []any{value.Map{"sha": first}, value.Map{"sha": head}}
	git("replace", head, first)
	history, err := reviewMembership(ctx, p, dir, rows, 2, []string{target, first, head})
	if err != nil || history.Mode != "local" || history.Target != target || !value.Equal(history.NewCommits, value.Map{first: 1, head: 0}) {
		t.Fatal(history, err)
	}
	rows[0] = value.Map{"sha": target}
	if _, err := reviewMembership(ctx, p, dir, rows, 2, nil); err == nil {
		t.Fatal("target-only commit counted")
	}
}

func TestReviewRevisions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"complete", "unmodified", "deleted", "repeated", "tie", "no original", "new body", "changing", "incomplete", "cursor", "no access"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			calls := 0
			api := apiFunc(func(ctx context.Context, m, path string, input value.Map) (any, error) {
				calls++
				if m != "POST" || path != "graphql" || input["query"] != editsQuery || value.Obj(input["variables"])["id"] != "node" {
					return nil, fmt.Errorf("wrong request")
				}
				if mode == "no access" {
					return value.Map{"errors": []any{"unavailable"}}, nil
				}
				first, last := "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z"
				second := value.Obj(input["variables"])["cursor"] == "next"
				row := value.Map{"id": "latest", "diff": "new", "editedAt": last}
				if second {
					row = value.Map{"id": "first", "diff": "old", "editedAt": first}
					switch mode {
					case "deleted":
						row["deletedAt"] = last
					case "repeated":
						row["id"] = "latest"
					case "tie":
						row["editedAt"] = last
					case "changing":
						if calls > 2 {
							row["diff"] = "different"
						}
					}
				}
				page := value.Map{"hasNextPage": !second || mode == "cursor", "endCursor": "next"}
				conn := value.Map{"totalCount": 2, "nodes": []any{row}, "pageInfo": page}
				node := value.Map{"id": "node", "body": "new", "createdAt": first, "lastEditedAt": last, "includesCreatedEdit": true, "userContentEdits": conn}
				switch mode {
				case "unmodified":
					node["lastEditedAt"], node["includesCreatedEdit"] = nil, false
					conn["totalCount"], conn["nodes"], page["hasNextPage"] = 0, []any{}, false
				case "no original":
					node["includesCreatedEdit"] = false
				case "new body":
					node["body"] = "edited"
				case "incomplete":
					conn["totalCount"] = 3
				}
				return value.Map{"data": value.Map{"node": node}}, nil
			})
			rows := stableRevisions(t.Context(), api, "node", "new")
			switch mode {
			case "complete":
				if len(rows) != 2 || rows[0].body != "old" || rows[1].body != "new" || calls != 4 {
					t.Fatal(rows, calls)
				}
			case "unmodified":
				if len(rows) != 1 || rows[0].id != "node" || calls != 2 {
					t.Fatal(rows, calls)
				}
			default:
				if rows != nil {
					t.Fatal(rows)
				}
			}
		})
	}
}

func TestReviewPushHistory(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"filtered", "changed", "wrong head"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			calls := 0
			api := apiFunc(func(ctx context.Context, m, path string, input value.Map) (any, error) {
				calls++
				head, id := "head", "event"
				if mode == "changed" && calls == 2 {
					id = "different"
				}
				if mode == "wrong head" {
					head = "stale"
				}
				return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"headRefOid": head, "timelineItems": value.Map{"totalCount": 19, "nodes": []any{value.Map{"id": id}}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
			})
			rows := stablePushes(t.Context(), api, Pull{Repository: "o/r", Head: "head", Number: 2})
			if (mode == "filtered") != (len(rows) == 1) {
				t.Fatal(rows)
			}
		})
	}
}
