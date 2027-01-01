// Package feedback constructs private follow-up proposals from fresh discussion,
// commit and publication evidence. It never dispatches a GitHub mutation.
package feedback

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Operation struct {
	InlineUnblocked bool      `json:"inlineUnblocked,omitempty"`
	ReviewUnblocked bool      `json:"reviewUnblocked,omitempty"`
	Path            string    `json:"path"`
	Status          string    `json:"status"`
	Kind            string    `json:"kind"`
	Head            string    `json:"head"`
	Source          value.Map `json:"source,omitempty"`
	Digest          string    `json:"sha256"`
}

type Inspection struct {
	github.ReviewFindings
	PR         string               `json:"pr"`
	Head       string               `json:"head"`
	Base       string               `json:"base"`
	Target     string               `json:"target"`
	Discussion string               `json:"discussion"`
	Operations []Operation          `json:"operations"`
	History    github.ReviewHistory `json:"commitEvidence"`
}

func (i Inspection) Report(full bool) value.Map {
	result := value.Obj(value.Clone(i))
	result["context"] = value.MustDigest(i)
	result["publicationAuthority"] = false
	if !full {
		proof := value.Obj(result["commitEvidence"])
		proof["count"] = len(i.History.Commits)
		delete(proof, "commits")
		ages := value.Map{}
		for _, sha := range i.candidates() {
			if n, ok := i.History.NewCommits[sha]; ok {
				ages[sha] = n
			}
		}
		proof["newCommits"] = ages
	}
	return result
}

func Inspect(ctx context.Context, api github.API, p github.Pull, dir string, discussion value.Map, journal publication.Journal) (Inspection, error) {
	if discussion["pr"] != p.URL || discussion["head"] != p.Head || discussion["base"] != p.Base || discussion["target"] != p.BaseTip {
		return Inspection{}, errors.New("discussion and review subject disagree")
	}
	if err := checkInlineCoverage(discussion); err != nil {
		return Inspection{}, err
	}
	findings, err := github.ReviewAnchors(ctx, api, p, discussion)
	if err != nil {
		return Inspection{}, err
	}
	result := Inspection{PR: p.URL, Head: p.Head, Base: p.Base, Target: p.BaseTip, Discussion: value.MustDigest(discussion), ReviewFindings: findings, Operations: []Operation{}}
	result.Operations, err = readOperations(ctx, journal, p.URL)
	if err != nil {
		return Inspection{}, err
	}
	result.History, err = github.ReviewCommits(ctx, api, p, dir, result.candidates())
	if err != nil {
		return Inspection{}, err
	}
	return result, nil
}

func readOperations(ctx context.Context, journal publication.Journal, pr string) ([]Operation, error) {
	operations := []Operation{}
	rows, err := journal.Operations(pr)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		req := value.Obj(row["request"])
		if !strings.EqualFold(value.String(req["target"]), pr) {
			return nil, errors.New("journal scope changed")
		}
		approved := value.Obj(req["approved"])
		path := value.String(row["operation"])
		delete(row, "operation")
		op := Operation{Path: path, Kind: value.String(req["kind"]), Head: value.String(approved["head"]), Source: value.Obj(approved["source"]), Status: value.String(row["status"]), Digest: value.MustDigest(row)}
		if op.Status == "pending" && op.Kind == "request-review" {
			op.InlineUnblocked = !journal.Blocks(ctx, row, "reply-inline")
			op.ReviewUnblocked = !journal.Blocks(ctx, row, "post-review")
		}
		operations = append(operations, op)
	}

	return operations, nil
}

func (i Inspection) CheckJournal(ctx context.Context, journal publication.Journal) error {
	current, err := readOperations(ctx, journal, i.PR)
	if err != nil {
		return err
	}
	if !value.Equal(i.Operations, current) {
		return errors.New("publication history changed during inspection")
	}
	return nil
}

// A missing GraphQL thread can hide an equivalent open request. Reject a
// partial discussion even if both individual APIs returned successful pages.
func checkInlineCoverage(discussion value.Map) error {
	inline := map[int]value.Map{}
	for _, raw := range value.List(discussion["inline_comments"]) {
		row := value.Obj(raw)
		id := value.Int(row["id"])
		if id <= 0 || inline[id] != nil {
			return errors.New("missing or duplicate inline comment")
		}
		inline[id] = row
	}
	for _, raw := range value.List(discussion["threads"]) {
		thread := value.Obj(raw)
		comments := value.List(thread["comments"])
		if len(comments) == 0 {
			return errors.New("review thread has no visible root")
		}
		root := value.Int(value.Obj(comments[0])["databaseId"])
		for n, item := range comments {
			comment := value.Obj(item)
			id := value.Int(comment["databaseId"])
			row := inline[id]
			if row == nil || !value.Text(row["node_id"]) || row["node_id"] != comment["id"] || !value.Equal(row["body"], comment["body"]) || !value.Text(row["html_url"]) || row["html_url"] != comment["url"] || n == 0 && (row["in_reply_to_id"] != nil || comment["replyTo"] != nil) || n > 0 && value.Int(row["in_reply_to_id"]) != root {
				return errors.New("inline discussion changed or thread membership incomplete")
			}
			delete(inline, id)
		}
	}
	if len(inline) > 0 {
		return errors.New("inline comment absent from thread history")
	}
	return nil
}

func (i Inspection) candidates() []string {
	var anchors []string
	for _, items := range i.Resolutions {
		for _, item := range items {
			if item.Anchor != "" {
				anchors = append(anchors, item.Anchor)
			}
		}
	}
	for _, s := range i.Sources {
		anchors = append(anchors, s.LinkedCommits...)
		if s.ReviewCommit != "" {
			anchors = append(anchors, s.ReviewCommit)
		}
	}
	for _, op := range i.Operations {
		if op.Head != "" {
			anchors = append(anchors, op.Head)
		}
	}
	slices.Sort(anchors)
	return slices.Compact(anchors)
}
