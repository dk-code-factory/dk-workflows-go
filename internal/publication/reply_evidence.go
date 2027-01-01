package publication

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func sameCommentURL(actual any, pr, fragment string) bool {
	base, suffix, ok := strings.Cut(value.String(actual), "#")
	return ok && strings.EqualFold(base, pr) && suffix == fragment
}

func replyRequest(op value.Map) (value.Map, error) {
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	if op["status"] != "verified" || !positive(value.Obj(op["receipt"])["id"]) || req["kind"] != a["kind"] || a["kind"] != "reply-inline" && a["kind"] != "reply-comment" || normalizedTarget(value.String(a["pr"])) != req["target"] {
		return nil, errors.New("original verified reply receipt required")
	}
	return a, nil
}

func (j Journal) replySnapshot(ctx context.Context, op value.Map) (value.Map, error) {
	a, err := replyRequest(op)
	if err != nil {
		return nil, err
	}
	if j.ReviewAPI == nil {
		return nil, errors.New("live reply reader required")
	}
	p := GitHubPublisher{API: j.ReviewAPI}
	pr := value.String(a["pr"])
	root, n, err := endpoint(pr)
	if err != nil {
		return nil, err
	}
	live, err := p.metadata(ctx, pr)
	if err != nil {
		return nil, err
	}
	actor, err := p.actor(ctx)
	if err != nil || !matchesPublicationActor(a, actor) {
		return nil, errors.Join(err, errors.New("reply actor changed"))
	}
	source := value.Obj(a["source"])
	inline := a["kind"] == "reply-inline"
	if !positive(source["id"]) || inline != (source["kind"] == "inline_comment") {
		return nil, errors.New("original structured reply source required")
	}
	route, fragment := root+"/issues/comments/", "issuecomment-"
	if inline {
		route, fragment = root+"/pulls/comments/", "discussion_r"
	}
	sourceRoute, sourceFragment := route, fragment
	switch source["kind"] {
	case "review":
		sourceRoute, sourceFragment = root+"/pulls/"+n+"/reviews/", "pullrequestreview-"
	case "inline_comment", "issue_comment":
	default:
		return nil, errors.New("unknown feedback source")
	}
	id := value.Int(source["id"])
	suffix := sourceFragment + strconv.Itoa(id)
	raw, err := p.API.Call(ctx, "GET", sourceRoute+strconv.Itoa(id), nil)
	if err != nil {
		return nil, err
	}
	original := value.Obj(raw)
	author := value.Obj(original["user"])["login"]
	if _, ok := original["body"].(string); !ok || !value.Equal(source["id"], original["id"]) || !sameCommentURL(source["url"], pr, suffix) || !sameCommentURL(original["html_url"], pr, suffix) || !value.Text(author) || source["author"] != nil && source["author"] != author {
		return nil, errors.New("original feedback identity changed")
	}
	items, err := p.replyList(ctx, a, false)
	if err != nil {
		return nil, err
	}
	listed := map[int]value.Map{}
	for _, item := range items {
		m := value.Obj(item)
		listed[value.Int(m["id"])] = m
	}
	if source["kind"] != "review" {
		row := listed[id]
		if row == nil || row["body"] != original["body"] || value.Obj(row["user"])["login"] != author || !sameCommentURL(row["html_url"], pr, suffix) || !value.Equal(row["in_reply_to_id"], original["in_reply_to_id"]) {
			return nil, errors.New("feedback list and source disagree")
		}
	}
	rid := value.Int(value.Obj(op["receipt"])["id"])
	if source["kind"] != "review" && rid == id || inline && rid == value.Int(a["parent"]) {
		return nil, errors.New("reply cannot be its own source or parent")
	}
	raw, err = p.API.Call(ctx, "GET", route+strconv.Itoa(rid), nil)
	remote := value.Obj(raw)
	state := "unavailable"
	if err != nil {
		if !errors.Is(err, github.ErrNotFound) || listed[rid] != nil {
			return nil, err
		}
		remote = nil
	} else {
		row := listed[rid]
		if _, ok := remote["body"].(string); !ok || row == nil || !value.Equal(remote["id"], rid) || !sameCommentURL(remote["html_url"], pr, fragment+strconv.Itoa(rid)) || !matchesPublicationActor(a, value.Obj(remote["user"])) || inline && !value.Equal(remote["in_reply_to_id"], a["parent"]) {
			return nil, errors.New("reply membership or identity changed")
		}
		for _, key := range []string{"body", "user", "html_url", "in_reply_to_id"} {
			if !value.Equal(row[key], remote[key]) {
				return nil, errors.New("reply list and individual observation disagree")
			}
		}
		state = "edited"
		if remote["body"] == a["body"] {
			state = "present"
		}
	}
	var thread value.Map
	if inline {
		number, _ := strconv.Atoi(n)
		pull := github.Pull{Repository: strings.TrimPrefix(root, "repos/"), Number: number, URL: pr, Head: value.String(live["headRefOid"])}
		thread, err = p.replyThread(ctx, pull, a, listed, original, remote, rid)
		if err != nil {
			return nil, err
		}
	}
	after, err := p.metadata(ctx, pr)
	if err != nil || !value.Equal(live, after) {
		return nil, errors.Join(err, errors.New("PR changed during reply inspection"))
	}
	return value.Map{"pr": live, "actor": actor["login"], "source": original, "thread": thread, "reply_state": state, "reply": remote}, nil
}

func (p GitHubPublisher) replyThread(ctx context.Context, pull github.Pull, a value.Map, listed map[int]value.Map, source, remote value.Map, rid int) (value.Map, error) {
	threads, err := github.Threads(ctx, p.API, pull)
	if err != nil {
		return nil, err
	}
	tid := value.Obj(a["source"])["thread_id"]
	parent, id := value.Int(a["parent"]), value.Int(source["id"])
	root := listed[parent]
	if !positive(a["parent"]) || root == nil || root["in_reply_to_id"] != nil || !sameCommentURL(root["html_url"], pull.URL, "discussion_r"+strconv.Itoa(parent)) || id != parent && !value.Equal(source["in_reply_to_id"], parent) {
		return nil, errors.New("routing parent contradicts original feedback")
	}
	for _, raw := range threads {
		t := value.Obj(raw)
		if t["id"] != tid {
			continue
		}
		comments := map[int]value.Map{}
		for i, item := range value.List(t["comments"]) {
			c := value.Obj(item)
			k := value.Int(c["databaseId"])
			if !positive(c["databaseId"]) || comments[k] != nil || i == 0 && k != parent {
				return nil, errors.New("ambiguous thread membership")
			}
			comments[k] = c
		}
		for key, row := range map[int]value.Map{parent: root, id: source, rid: remote} {
			c := comments[key]
			if row == nil && c == nil {
				continue
			}
			if row == nil || c == nil || !sameCommentURL(c["url"], pull.URL, "discussion_r"+strconv.Itoa(key)) || c["body"] != row["body"] || value.Obj(c["author"])["login"] != value.Obj(row["user"])["login"] || key == parent && c["replyTo"] != nil || key != parent && value.Obj(c["replyTo"])["id"] != comments[parent]["id"] {
				return nil, errors.New("thread and individual comment disagree")
			}
		}
		return value.Map{"id": tid, "parent": parent, "source": id}, nil
	}
	return nil, errors.New("original thread unavailable")
}
