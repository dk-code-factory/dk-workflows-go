package feedback

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var threadAnchor = regexp.MustCompile("^(pullrequestreview-|discussion_r)[1-9][0-9]*$")

func fullID(raw any) (int, error) {
	text := value.String(raw)
	if text == "" {
		text = strconv.Itoa(value.Int(raw))
	}
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 || strconv.Itoa(n) != text {
		return 0, errors.New("invalid thread database id")
	}
	return n, nil
}

func normalizeThreads(raw []any) ([]any, error) {
	threads := []any{}
	seen := map[int]bool{}
	for _, item := range raw {
		src := value.Obj(item)
		t := value.Map{}
		for _, k := range []string{"id", "isResolved", "viewerCanResolve", "isOutdated", "path", "line", "originalLine", "diffSide", "startLine"} {
			t[k] = src[k]
		}
		comments := []any{}
		for _, node := range value.List(src["comments"]) {
			c := value.Obj(node)
			id, err := fullID(c["databaseId"])
			if err != nil || seen[id] {
				return nil, errors.New("invalid or repeated thread comment identity")
			}
			seen[id] = true
			review := value.Obj(c["pullRequestReview"])
			var reference any
			if review["databaseId"] != nil {
				reviewID, err := fullID(review["databaseId"])
				if err != nil {
					return nil, err
				}
				reference = "pullrequestreview-" + strconv.Itoa(reviewID)
			}
			comments = append(comments, value.Map{"reference": c["id"], "databaseId": id, "author": value.Obj(c["author"])["login"], "createdAt": c["createdAt"], "updatedAt": c["updatedAt"], "reviewNodeId": review["id"], "reviewReference": reference, "url": c["url"], "text": value.String(c["body"])})
		}
		slices.SortStableFunc(comments, func(a, b any) int {
			return strings.Compare(value.String(value.Obj(a)["createdAt"]), value.String(value.Obj(b)["createdAt"]))
		})
		t["comments"] = comments
		threads = append(threads, t)
	}
	slices.SortFunc(threads, func(a, b any) int {
		return strings.Compare(value.String(value.Obj(a)["id"]), value.String(value.Obj(b)["id"]))
	})
	return threads, nil
}

func threadView(metadata value.Map, repository string, threads []any, anchor string) (value.Map, error) {
	items, refs := []any{}, []any{}
	for _, raw := range threads {
		t := value.Obj(raw)
		comments := value.List(t["comments"])
		if anchor != "" {
			for _, item := range comments {
				c := value.Obj(item)
				if c["reviewReference"] == anchor || "discussion_r"+strconv.Itoa(value.Int(c["databaseId"])) == anchor {
					refs = append(refs, t["id"])
					break
				}
			}
		}
		if t["isResolved"] == true {
			continue
		}
		if len(comments) == 0 {
			return nil, errors.New("unresolved thread has no root comment")
		}
		root := value.Obj(comments[0])
		items = append(items, value.Map{"reference": t["id"], "commentReference": root["reference"], "url": root["url"], "path": t["path"], "line": t["line"], "originalLine": t["originalLine"], "isOutdated": t["isOutdated"], "text": root["text"], "conversation": comments})
	}
	line := func(item value.Map) int {
		for _, k := range []string{"line", "originalLine"} {
			if n := value.Int(item[k]); n > 0 {
				return n
			}
		}
		return 1<<31 - 1
	}
	slices.SortFunc(items, func(a, b any) int {
		x, y := value.Obj(a), value.Obj(b)
		return cmp.Or(strings.Compare(value.String(x["path"]), value.String(y["path"])), cmp.Compare(line(x), line(y)), strings.Compare(value.String(x["reference"]), value.String(y["reference"])))
	})
	ih, err := snapshotHash(items)
	if err != nil {
		return nil, err
	}
	th, err := snapshotHash(threads)
	if err != nil {
		return nil, err
	}
	out := value.Map{"schemaVersion": 1, "complete": true, "repository": repository, "pullRequest": metadata, "itemCount": len(items), "items": items, "itemsSha256": ih, "threads": threads, "threadCount": len(threads), "threadsSha256": th}
	if anchor != "" {
		field := "reviewReference"
		if strings.HasPrefix(anchor, "discussion_r") {
			if len(refs) != 1 {
				return nil, errors.New("inline selection requires exactly one thread")
			}
			field = "commentReference"
		}
		out["selection"] = value.Map{field: anchor, "threadReferences": refs}
	}
	return out, nil
}

func (s Snapshots) Threads(ctx context.Context, input value.Map) (value.Map, error) {
	anchor := value.String(input["anchor"])
	if _, ok := input["anchor"]; ok && !threadAnchor.MatchString(anchor) {
		return nil, errors.New("invalid review or inline comment selection")
	}
	if raw, exists := input["artifact"]; exists {
		if _, ok := raw.(bool); !ok {
			return nil, errors.New("artifact must be boolean")
		}
	}
	prior := ""
	for range 3 {
		metadata, raw, err := github.SnapshotThreads(ctx, s.API, s.Repository, s.PR)
		if err != nil {
			return nil, err
		}
		threads, err := normalizeThreads(raw)
		if err != nil {
			return nil, err
		}
		_, repo, _ := strings.Cut(strings.TrimPrefix(s.Repository, "remote:"), "/")
		out, err := threadView(metadata, repo, threads, anchor)
		if err != nil {
			return nil, err
		}
		digest, err := snapshotHash(out)
		if err != nil {
			return nil, err
		}
		if prior == digest {
			if input["artifact"] == true {
				return s.save("threads", out)
			}
			return out, nil
		}
		prior = digest
	}
	return nil, errors.New("PR review threads changed during collection")
}
