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
	Path   string    `json:"path"`
	Status string    `json:"status"`
	Kind   string    `json:"kind"`
	Head   string    `json:"head"`
	Source value.Map `json:"source,omitempty"`
	Digest string    `json:"sha256"`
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
	}
	return result
}

func Inspect(ctx context.Context, api github.API, p github.Pull, dir string, discussion value.Map, journal publication.Journal) (Inspection, error) {
	if discussion["pr"] != p.URL || discussion["head"] != p.Head || discussion["base"] != p.Base || discussion["target"] != p.BaseTip {
		return Inspection{}, errors.New("discussion and review subject disagree")
	}
	findings, err := github.ReviewAnchors(ctx, api, p, discussion)
	if err != nil {
		return Inspection{}, err
	}
	result := Inspection{PR: p.URL, Head: p.Head, Base: p.Base, Target: p.BaseTip, Discussion: value.MustDigest(discussion), ReviewFindings: findings, Operations: []Operation{}}
	var anchors []string
	for _, items := range findings.Resolutions {
		for _, item := range items {
			if item.Anchor != "" {
				anchors = append(anchors, item.Anchor)
			}
		}
	}
	for _, s := range findings.Sources {
		if s.ReviewCommit != "" {
			anchors = append(anchors, s.ReviewCommit)
		}
	}
	result.Operations, err = readOperations(journal, p.URL)
	if err != nil {
		return Inspection{}, err
	}
	for _, op := range result.Operations {
		if op.Head != "" {
			anchors = append(anchors, op.Head)
		}
	}
	slices.Sort(anchors)
	result.History, err = github.ReviewCommits(ctx, api, p, dir, slices.Compact(anchors))
	if err != nil {
		return Inspection{}, err
	}
	return result, nil
}

func readOperations(journal publication.Journal, pr string) ([]Operation, error) {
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
		operations = append(operations, op)
	}

	return operations, nil
}

func (i Inspection) CheckJournal(journal publication.Journal) error {
	current, err := readOperations(journal, i.PR)
	if err != nil {
		return err
	}
	if !value.Equal(i.Operations, current) {
		return errors.New("publication history changed during inspection")
	}
	return nil
}
