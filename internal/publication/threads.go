package publication

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (p GitHubPublisher) thread(ctx context.Context, request value.Map, checkHead bool) (value.Map, error) {
	if !value.Text(request["thread"]) || !positive(request["parent"]) {
		return nil, errors.New("verified thread and root comment identities required")
	}
	raw, err := p.API.Call(ctx, "POST", "graphql", value.Map{"query": `query($id:ID!){node(id:$id){... on PullRequestReviewThread{id isResolved viewerCanResolve resolvedBy{databaseId} pullRequest{url headRefOid} comments(first:1){nodes{databaseId}}}}}`, "variables": value.Map{"id": request["thread"]}})
	if err != nil {
		return nil, err
	}
	response := value.Obj(raw)
	if response["errors"] != nil && !value.Equal(response["errors"], []any{}) {
		return nil, errors.New("thread read returned GraphQL errors")
	}
	node := value.Obj(value.Obj(response["data"])["node"])
	pull := value.Obj(node["pullRequest"])
	comments := value.List(value.Obj(node["comments"])["nodes"])
	resolved, valid := node["isResolved"].(bool)
	if node["id"] != request["thread"] || !valid || !strings.EqualFold(value.String(pull["url"]), value.String(request["pr"])) || checkHead && pull["headRefOid"] != request["head"] || len(comments) != 1 || !value.Equal(value.Obj(comments[0])["databaseId"], request["parent"]) {
		return nil, errors.New("thread identity, root, PR or reviewed head changed")
	}
	if request["publication_authority"] != nil && !resolved && node["viewerCanResolve"] != true {
		return nil, errors.New("current GitHub actor cannot resolve the selected thread")
	}
	result := value.Map{"thread": node["id"], "parent": request["parent"], "resolved": resolved}
	if request["publication_authority"] != nil && resolved {
		resolver := value.Obj(node["resolvedBy"])["databaseId"]
		if !positive(resolver) {
			return nil, errors.New("current thread resolution actor is unavailable")
		}
		result["resolved_by"] = resolver
	}
	return result, nil
}

func (p GitHubPublisher) checkAnsweredThread(ctx context.Context, request value.Map) error {
	if p.ReplyJournal == nil || !value.Text(request["answer_operation"]) || request["feedback_proof"] == nil && request["publication_authority"] == nil {
		return errors.New("thread resolution requires its verified answer journal operation")
	}
	reply, err := p.ReplyJournal.Load(value.String(request["answer_operation"]))
	if err != nil {
		return err
	}
	approved := value.Obj(value.Obj(reply["request"])["approved"])
	if reply["status"] != "verified" || approved["kind"] != "reply-inline" || approved["pr"] != request["pr"] || !value.Equal(approved["parent"], request["parent"]) || approved["head"] != request["head"] || !value.Text(approved["body"]) {
		return errors.New("thread resolution answer is unverified or belongs to different feedback")
	}
	if request["publication_authority"] == nil && (approved["body"] != request["body"] || approved["feedback_identity"] != request["feedback_identity"] || !value.Equal(approved["feedback_proof"], request["feedback_proof"])) {
		return errors.New("thread resolution answer does not match the verified managed feedback")
	}
	if request["publication_authority"] != nil && approved["publication_authority"] == nil && approved["feedback_proof"] == nil {
		return errors.New("thread resolution answer lacks controller-owned provenance")
	}
	if _, err = p.Observe(ctx, reply); err != nil {
		return err
	}
	return p.authorize(ctx, approved)
}
