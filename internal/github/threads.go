package github

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const threadsQuery = `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){url headRefOid reviewThreads(first:100,after:$cursor){nodes{id isResolved isOutdated path line startLine diffSide startDiffSide resolvedBy{login} comments(first:100){nodes{id databaseId body url createdAt updatedAt author{login} originalCommit{oid} commit{oid} replyTo{id} pullRequestReview{id databaseId state}} pageInfo{hasNextPage endCursor}}} pageInfo{hasNextPage endCursor}}}}}`
const commentsQuery = `query($id:ID!,$cursor:String){node(id:$id){... on PullRequestReviewThread{id pullRequest{url headRefOid} comments(first:100,after:$cursor){nodes{id databaseId body url createdAt updatedAt author{login} originalCommit{oid} commit{oid} replyTo{id} pullRequestReview{id databaseId state}} pageInfo{hasNextPage endCursor}}}}}`

func graph(ctx context.Context, api API, query string, variables value.Map) (value.Map, error) {
	raw, e := api.Call(ctx, "POST", "graphql", value.Map{"query": query, "variables": variables})
	if e != nil {
		return nil, e
	}
	m := value.Obj(raw)
	if raw := m["errors"]; raw != nil {
		list, ok := raw.([]any)
		if !ok || len(list) > 0 {
			return nil, errors.New("GitHub returned incomplete GraphQL evidence")
		}
	}
	data := value.Obj(m["data"])
	if data == nil {
		return nil, errors.New("GitHub GraphQL data missing")
	}
	return data, nil
}
func page(connection value.Map, seen map[string]bool) ([]any, string, bool, error) {
	list := value.List(connection["nodes"])
	info := value.Obj(connection["pageInfo"])
	next, ok := info["hasNextPage"].(bool)
	if list == nil || !ok {
		return nil, "", false, errors.New("incomplete GraphQL connection")
	}
	cursor := value.String(info["endCursor"])
	if next && (cursor == "" || seen[cursor] || len(list) == 0) {
		return nil, "", false, errors.New("GraphQL pagination did not advance")
	}
	seen[cursor] = true
	return list, cursor, next, nil
}

// Threads includes every comment page in every review thread. REST inline
// comments alone omit thread resolution and therefore cannot establish closure.
func Threads(ctx context.Context, api API, p Pull) ([]any, error) {
	return collectThreads(ctx, api, p, threadsQuery, commentsQuery, false)
}

func collectThreads(ctx context.Context, api API, p Pull, threadQuery, commentQuery string, snapshot bool) ([]any, error) {
	parts := strings.Split(p.Repository, "/")
	if len(parts) != 2 {
		return nil, errors.New("invalid repository")
	}
	variables := value.Map{"owner": parts[0], "name": parts[1], "number": p.Number, "cursor": nil}
	result := []any{}
	cursors, ids := map[string]bool{}, map[string]bool{}
	for n := 0; n < 10000; n++ {
		data, e := graph(ctx, api, threadQuery, variables)
		if e != nil {
			return nil, e
		}
		pull := value.Obj(value.Obj(data["repository"])["pullRequest"])
		if !strings.EqualFold(value.String(pull["url"]), p.URL) || pull["headRefOid"] != p.Head {
			return nil, errors.New("PR changed while collecting review threads")
		}
		connection := value.Obj(pull["reviewThreads"])
		threads, cursor, more, e := page(connection, cursors)
		if e != nil {
			return nil, e
		}
		for _, raw := range threads {
			thread := value.Obj(raw)
			id := value.String(thread["id"])
			if id == "" || ids[id] {
				return nil, errors.New("missing or duplicate review thread")
			}
			ids[id] = true
			if _, ok := thread["isResolved"].(bool); !ok {
				return nil, errors.New("review thread resolution state missing")
			}
			if _, ok := thread["isOutdated"].(bool); !ok {
				return nil, errors.New("review thread outdated state missing")
			}
			commentConnection := value.Obj(thread["comments"])
			seen := map[string]bool{}
			comments, commentCursor, next, e := page(commentConnection, seen)
			if e != nil {
				return nil, e
			}
			comments = append([]any{}, comments...)
			for pages := 0; next; pages++ {
				if pages >= 10000 {
					return nil, errors.New("thread comment pagination exceeded bound")
				}
				data, e = graph(ctx, api, commentQuery, value.Map{"id": id, "cursor": commentCursor})
				if e != nil {
					return nil, e
				}
				var items []any
				node := value.Obj(data["node"])
				parent := value.Obj(node["pullRequest"])
				if node["id"] != id || !strings.EqualFold(value.String(parent["url"]), p.URL) || parent["headRefOid"] != p.Head {
					return nil, errors.New("review thread identity or head changed during pagination")
				}
				items, commentCursor, next, e = page(value.Obj(node["comments"]), seen)
				if e != nil {
					return nil, e
				}
				comments = append(comments, items...)
			}
			commentIDs := map[string]any{}
			unique := []any{}
			for _, r := range comments {
				cid := value.String(value.Obj(r)["id"])
				if snapshot && cid != "" && commentIDs[cid] != nil && value.Equal(commentIDs[cid], r) {
					continue
				}
				if cid == "" || commentIDs[cid] != nil {
					return nil, errors.New("missing or repeated review thread comment")
				}
				commentIDs[cid] = r
				unique = append(unique, r)
			}
			thread["comments"] = unique
			result = append(result, thread)
		}
		if !more {
			return result, nil
		}
		variables["cursor"] = cursor
	}
	return nil, errors.New("review thread pagination exceeded bound")
}
