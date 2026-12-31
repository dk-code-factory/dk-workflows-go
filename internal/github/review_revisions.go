package github

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const editFields = `{ id body createdAt lastEditedAt includesCreatedEdit userContentEdits(first:100,after:$cursor){totalCount nodes{id editedAt deletedAt diff} pageInfo{hasNextPage endCursor}} }`
const editsQuery = `query($id:ID!,$cursor:String){node(id:$id){
 ... on IssueComment ` + editFields + `
 ... on PullRequestReview ` + editFields + `
 ... on PullRequestReviewComment ` + editFields + `
}}`
const pushesQuery = `query($owner:String!,$name:String!,$number:Int!,$cursor:String){
 repository(owner:$owner,name:$name){pullRequest(number:$number){
 headRefOid timelineItems(first:100,after:$cursor,itemTypes:[HEAD_REF_FORCE_PUSHED_EVENT]){
 totalCount nodes{... on HeadRefForcePushedEvent{id createdAt afterCommit{oid}}} pageInfo{hasNextPage endCursor}
 }}}}`

type reviewRevision struct {
	id, body string
	at       time.Time
}

// Revision bodies are transient. A partial history cannot establish a
// finding's introduction, even when the newest edit matches the live body.
func reviewConnection(ctx context.Context, api API, query string, variables value.Map, field string) (value.Map, []value.Map, error) {
	seen, ids := map[string]bool{}, map[string]bool{}
	var rows []value.Map
	var metadata value.Map
	total := -1
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		data, err := graph(ctx, api, query, maps.Clone(variables))
		if err != nil {
			return nil, nil, err
		}
		node := value.Obj(data["node"])
		if field == "timelineItems" {
			node = value.Obj(value.Obj(data["repository"])["pullRequest"])
		}
		conn := value.Obj(node[field])
		count := value.Int(conn["totalCount"])
		current := maps.Clone(node)
		delete(current, field)
		if !value.Equal(count, conn["totalCount"]) || count < 0 || total >= 0 && (count != total || !value.Equal(metadata, current)) {
			return nil, nil, errors.New("review history changed during pagination")
		}
		total, metadata = count, current
		items, cursor, next, err := page(conn, seen)
		if err != nil {
			return nil, nil, err
		}
		for _, raw := range items {
			row := value.Obj(raw)
			id := value.String(row["id"])
			if !value.Text(id) || ids[id] {
				return nil, nil, errors.New("missing or duplicate history node")
			}
			ids[id] = true
			rows = append(rows, row)
		}
		// GitHub's timeline total includes events outside the force-push filter.
		if len(rows) > total || !next && field == "userContentEdits" && len(rows) != total {
			return nil, nil, errors.New("incomplete review history")
		}
		if !next {
			return metadata, rows, nil
		}
		variables["cursor"] = cursor
	}
}

func reviewTime(raw any) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value.String(raw))
}

func captureRevisions(ctx context.Context, api API, id, body string) ([]reviewRevision, error) {
	node, edits, err := reviewConnection(ctx, api, editsQuery, value.Map{"id": id}, "userContentEdits")
	if err != nil {
		return nil, err
	}
	created, err := reviewTime(node["createdAt"])
	if err != nil || node["id"] != id || node["body"] != body || id == "" {
		return nil, errors.New("source changed during revision capture")
	}
	if node["includesCreatedEdit"] == false && len(edits) == 0 && node["lastEditedAt"] == nil {
		return []reviewRevision{{id, body, created}}, nil
	}
	latest, err := reviewTime(node["lastEditedAt"])
	if err != nil || node["includesCreatedEdit"] != true || len(edits) == 0 {
		return nil, errors.New("original edit unavailable")
	}
	var chain []reviewRevision
	for _, edit := range edits {
		at, err := reviewTime(edit["editedAt"])
		text, ok := edit["diff"].(string)
		if err != nil || !ok || edit["deletedAt"] != nil {
			return nil, errors.New("deleted or missing edit")
		}
		chain = append(chain, reviewRevision{value.String(edit["id"]), text, at})
	}
	slices.SortFunc(chain, func(a, b reviewRevision) int { return a.at.Compare(b.at) })
	for i := 1; i < len(chain); i++ {
		if chain[i-1].at.Equal(chain[i].at) {
			return nil, errors.New("ambiguous edit order")
		}
	}
	last := chain[len(chain)-1]
	if !chain[0].at.Equal(created) || !last.at.Equal(latest) || last.body != body {
		return nil, errors.New("incomplete original-to-current edit history")
	}
	return chain, nil
}

func stableRevisions(ctx context.Context, api API, id, body string) []reviewRevision {
	first, err := captureRevisions(ctx, api, id, body)
	if err != nil {
		return nil
	}
	second, err := captureRevisions(ctx, api, id, body)
	if err != nil || !slices.Equal(first, second) {
		return nil
	}
	return first
}

func stablePushes(ctx context.Context, api API, p Pull) []value.Map {
	owner, repo, _ := strings.Cut(p.Repository, "/")
	var prior []value.Map
	for range 2 {
		metadata, rows, err := reviewConnection(ctx, api, pushesQuery, value.Map{"owner": owner, "name": repo, "number": p.Number}, "timelineItems")
		if err != nil || metadata["headRefOid"] != p.Head {
			return nil
		}
		if prior != nil && !value.Equal(prior, rows) {
			return nil
		}
		if len(rows) == 0 {
			return nil
		}
		prior = rows
	}
	return prior
}
