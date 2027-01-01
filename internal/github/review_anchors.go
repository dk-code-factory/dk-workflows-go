package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// FindingSource carries discussion identity without retaining any revision text.
type FindingSource struct {
	Reference      string   `json:"reference"`
	Kind           string   `json:"kind"`
	ID             int      `json:"id"`
	NodeID         string   `json:"nodeId"`
	URL            string   `json:"url"`
	CreatedAt      string   `json:"createdAt"`
	LinkedCommits  []string `json:"linkedCommits"`
	ReviewCommit   string   `json:"reviewCommit,omitempty"`
	Thread         string   `json:"thread,omitempty"`
	Parent         int      `json:"parent,omitempty"`
	OriginalInline bool     `json:"originalInline,omitempty"`
	Resolved       bool     `json:"resolved,omitempty"`
	Outdated       bool     `json:"outdated,omitempty"`
}

type FindingResolution struct {
	ID          string `json:"findingId"`
	Source      string `json:"source"`
	SourceID    int    `json:"sourceId"`
	Status      string `json:"status"`
	Reason      string `json:"reason"`
	Anchor      string `json:"anchor,omitempty"`
	Revision    string `json:"revision,omitempty"`
	RequestedAt string `json:"requestedAt,omitempty"`
	Push        string `json:"push,omitempty"`
	Metadata    string `json:"reportMetadata,omitempty"`
}

type ReviewFindings struct {
	Sources     map[string]FindingSource                `json:"sources"`
	Resolutions map[string]map[string]FindingResolution `json:"resolutions"`
}

func ReviewAnchors(ctx context.Context, api API, p Pull, discussion value.Map) (ReviewFindings, error) {
	result := ReviewFindings{map[string]FindingSource{}, map[string]map[string]FindingResolution{}}
	bodies := map[string]string{}
	add := func(s FindingSource, body any) error {
		if _, exists := bodies[s.Reference]; exists || s.ID <= 0 || !value.Text(s.Reference) {
			return errors.New("missing or duplicate discussion identity")
		}
		bodies[s.Reference] = value.String(body)
		s.LinkedCommits = linkedCommits(p.Host, bodies[s.Reference])
		result.Sources[s.Reference] = s
		return nil
	}
	for _, field := range []string{"reviews", "comments"} {
		for _, raw := range value.List(discussion[field]) {
			m := value.Obj(raw)
			id := value.Int(m["id"])
			s := FindingSource{ID: id, NodeID: value.String(m["node_id"]), URL: value.String(m["html_url"]), CreatedAt: value.String(m["created_at"]), Reference: fmt.Sprintf("issuecomment-%d", id), Kind: "issue_comment"}
			if field == "reviews" {
				s.Reference = fmt.Sprintf("pullrequestreview-%d", id)
				s.Kind = "review"
				s.CreatedAt = value.String(m["submitted_at"])
				s.ReviewCommit = value.String(m["commit_id"])
			}
			if err := add(s, m["body"]); err != nil {
				return ReviewFindings{}, err
			}
		}
	}
	for _, raw := range value.List(discussion["threads"]) {
		thread := value.Obj(raw)
		parent := 0
		for i, item := range value.List(thread["comments"]) {
			m := value.Obj(item)
			id := value.Int(m["databaseId"])
			if i == 0 {
				parent = id
			}
			node := value.String(m["id"])
			s := FindingSource{Reference: node, NodeID: node, ID: id, Kind: "inline_comment", URL: value.String(m["url"]), CreatedAt: value.String(m["createdAt"]), Thread: value.String(thread["id"]), Parent: parent, OriginalInline: i == 0 && m["replyTo"] == nil, Resolved: value.Bool(thread["isResolved"]), Outdated: value.Bool(thread["isOutdated"])}
			review := value.Obj(m["pullRequestReview"])
			associated := result.Sources[fmt.Sprintf("pullrequestreview-%d", value.Int(review["databaseId"]))]
			if s.OriginalInline && associated.NodeID != "" && associated.NodeID == review["id"] {
				s.ReviewCommit = associated.ReviewCommit
			}
			if err := add(s, m["body"]); err != nil {
				return ReviewFindings{}, err
			}
		}
	}
	var pushes []value.Map
	for ref, body := range bodies {
		if result.Sources[ref].Kind == "issue_comment" && qodoID.MatchString(body) {
			pushes = stablePushes(ctx, api, p)
			break
		}
	}
	for ref, s := range result.Sources {
		body := bodies[ref]
		var chain []reviewRevision
		if s.NodeID != "" && value.Text(body) && (s.Kind != "issue_comment" || qodoID.MatchString(body)) {
			chain = stableRevisions(ctx, api, s.NodeID, body)
		}
		result.Resolutions[ref] = resolveFindings(p, s, body, chain, pushes)
	}
	return result, ctx.Err()
}

func resolveFindings(p Pull, s FindingSource, body string, chain []reviewRevision, pushes []value.Map) map[string]FindingResolution {
	ids, valid := qodoFindings(body)
	structured := len(ids) > 0
	if !structured {
		ids[s.Reference] = canonicalFinding(body)
	}
	created, err := reviewTime(s.CreatedAt)
	if len(chain) == 0 || s.Kind != "review" && (err != nil || !created.Equal(chain[0].at)) {
		valid = false
	}
	edits := make([]map[string]string, len(chain))
	for i, r := range chain {
		if structured {
			parsed, ok := qodoFindings(r.body)
			if !ok {
				valid = false
			}
			edits[i] = parsed
		} else if canonicalFinding(r.body) != ids[s.Reference] {
			valid = false
		}
	}
	results := map[string]FindingResolution{}
	for id, digest := range ids {
		r := FindingResolution{ID: id, Source: s.Reference, SourceID: s.ID, Status: "unknown", Reason: "ambiguous finding or unavailable history"}
		if valid {
			first := 0
			if structured {
				first = len(chain)
				for i, edit := range edits {
					got, present := edit[id]
					if !present && first == len(chain) {
						continue
					}
					if !present || got != digest {
						first = len(chain)
						break
					}
					first = min(first, i)
				}
			}
			if first < len(chain) {
				revision := chain[first]
				r.Reason = "no immutable review commit binding"
				if s.Kind == "issue_comment" && structured {
					r.Anchor, r.Metadata, r.Push = reportHead(p, revision, pushes)
					r.Reason = "report head arrival unproved"
				} else if first == 0 && (s.Kind == "review" || s.OriginalInline) && reviewSHA.MatchString(s.ReviewCommit) {
					r.Anchor = s.ReviewCommit
				}
				if r.Anchor != "" {
					r.Status = "resolved"
					r.Revision = revision.id
					r.RequestedAt = revision.at.UTC().Format(time.RFC3339Nano)
					r.Reason = "original associated review commit"
					if r.Push != "" {
						r.Reason = "first stable finding revision with proven push"
					}
				}
			}
		}
		results[id] = r
	}
	return results
}

func reportHead(p Pull, r reviewRevision, pushes []value.Map) (string, string, string) {
	pattern := `<!--\s*(` + regexp.QuoteMeta("https://"+p.Host+"/"+p.Repository+"/commit/") + `([0-9a-f]{40}))\s*-->`
	all := regexp.MustCompile(pattern).FindAllStringSubmatch(r.body, -1)
	footer := regexp.MustCompile(`(?m)^ {0,3}` + pattern + `[ \t]*(?:\n\s*\*Powered by \[Qodo\]\(https://www\.qodo\.ai/?\)\*)?\s*\z`).FindStringIndex(r.body)
	_, comments, ok := findingMarkup(r.body)
	if !ok || footer == nil || len(all) == 0 || !comments[footer[0]+strings.Index(r.body[footer[0]:], "<!--")] {
		return "", "", ""
	}
	if _, outside, valid := findingCode(r.body[:footer[0]]); !valid || uncertainCode.MatchString(outside) {
		return "", "", ""
	}
	url, sha := all[0][1], all[0][2]
	for _, m := range all {
		if m[2] != sha {
			return "", "", ""
		}
	}
	var latest time.Time
	var push string
	for _, event := range pushes {
		at, err := reviewTime(event["createdAt"])
		if value.Obj(event["afterCommit"])["oid"] != sha {
			continue
		}
		if err != nil {
			return "", "", ""
		}
		if !at.After(r.at) && at.After(latest) {
			latest, push = at, value.String(event["id"])
		}
	}
	if push == "" {
		return "", "", ""
	}
	return sha, url, push
}

// Permalinks are candidates for inspection only. They cannot establish
// a review binding or prove when a finding was introduced.
var discussionURL = regexp.MustCompile(`https://[^\s<>\[\]()]+`)
var commitPath = regexp.MustCompile(`^/[^/]+/[^/]+/(?:commit|pull/[0-9]+/commits)/([0-9a-f]{40})$`)

func linkedCommits(host, body string) []string {
	ids := []string{}
	for _, raw := range discussionURL.FindAllString(body, -1) {
		u, err := url.Parse(strings.TrimRight(raw, ".,;"))
		if err != nil || u.User != nil || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		if m := commitPath.FindStringSubmatch(u.EscapedPath()); m != nil {
			ids = append(ids, m[1])
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
