package feedback

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type assessment struct {
	Head     string    `json:"head"`
	Context  string    `json:"context"`
	Findings []finding `json:"findings"`
}
type finding struct {
	Key         string `json:"key"`
	Source      string `json:"source"`
	Disposition string `json:"disposition"`
	Evidence    string `json:"evidence"`
	Requests    []struct {
		Reference string `json:"reference"`
		ID        string `json:"findingId"`
	} `json:"requests"`
	Latest     string    `json:"latestRequest"`
	Operations []string  `json:"operations"`
	Correction string    `json:"correction"`
	Location   value.Map `json:"location"`
	Coverage   *struct {
		Open     []string `json:"openThreads"`
		Current  []string `json:"currentRequests"`
		Evidence string   `json:"evidence"`
	} `json:"coverage"`
}

// Plan takes permission ceilings from the caller's effective configuration.
// An assessment can group requests, but cannot supply a commit or an age.
func (i Inspection) Plan(input value.Map, reply, post bool) (value.Map, error) {
	data, err := value.Canonical(input)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var a assessment
	if err := dec.Decode(&a); err != nil {
		return nil, err
	}
	if a.Head != i.Head || len(a.Head) != 40 || a.Context != value.MustDigest(i) || a.Findings == nil {
		return nil, errors.New("current head, inspection context and assessments required")
	}
	seen := map[string]bool{}
	outcomes := []any{}
	for _, f := range a.Findings {
		if !value.Text(f.Key) || seen[f.Key] || !value.Text(f.Evidence) || i.Sources[f.Source].ID <= 0 {
			return nil, errors.New("unique finding key, known source and independent evidence required")
		}
		seen[f.Key] = true
		outcome := value.Map{"key": f.Key, "source": f.Source, "disposition": f.Disposition}
		switch f.Disposition {
		case "confirmed", "fixed", "rejected", "uncertain", "accepted", "deferred":
		default:
			return nil, errors.New("unsupported finding disposition")
		}
		status := "excluded"
		if f.Disposition == "confirmed" && !i.Sources[f.Source].Resolved {
			status, err = i.route(f, outcome, reply, post)
			if err != nil {
				return nil, fmt.Errorf("finding %s: %w", f.Key, err)
			}
		}
		outcome["status"] = status
		outcomes = append(outcomes, outcome)
	}
	return value.Map{"head": a.Head, "findings": outcomes, "publicationAuthority": false}, nil
}

func (i Inspection) route(f finding, out value.Map, reply, post bool) (string, error) {
	refs := map[string]bool{}
	var destination github.FindingSource
	age := len(i.History.Commits)
	unknown := false
	record := func(ref, anchor string) {
		n, ok := i.History.NewCommits[anchor]
		if !ok || !slices.Contains(i.History.Commits, anchor) {
			if ref == f.Latest {
				unknown = true
			}
			return
		}
		age = min(age, n)
	}
	for _, req := range f.Requests {
		ref := req.Reference
		s, ok := i.Sources[ref]
		if !ok || refs[ref] {
			return "", errors.New("unknown or duplicate equivalent request")
		}
		refs[ref] = true
		identities := i.Resolutions[ref]
		id := req.ID
		if id == "" && len(identities) == 1 {
			for key := range identities {
				id = key
			}
		}
		resolution, ok := identities[id]
		if !ok {
			return "", errors.New("select a resolved finding identity for each request")
		}
		anchor := ""
		if resolution.Status == "resolved" {
			anchor = resolution.Anchor
		}
		record(ref, anchor)
		if s.Kind == "inline_comment" && !s.Resolved && (destination.ID == 0 || ref == f.Source) {
			destination = s
		}
	}
	if !refs[f.Source] {
		return "", errors.New("original finding required")
	}
	open := destination.ID != 0
	inline := open && reply
	pending := []string{}
	matched := 0
	for _, op := range i.Operations {
		equivalent := slices.Contains(f.Operations, op.Path)
		allowed := op.Kind == "request-review" && ((inline && op.InlineUnblocked) || (!inline && op.ReviewUnblocked))
		if equivalent && op.Status != "verified" && op.Status != "not_applied" || op.Status == "pending" && !allowed {
			pending = append(pending, op.Path)
		}
		if !equivalent {
			continue
		}
		matched++
		if op.Status == "not_applied" {
			if op.Path == f.Latest {
				return "", errors.New("unapplied operation cannot be latest")
			}
			continue
		}
		refs[op.Path] = true
		if op.Status == "verified" {
			record(op.Path, op.Head)
		}
	}
	if matched != len(f.Operations) || !refs[f.Latest] {
		return "", errors.New("known operations and latest substantive request required")
	}
	c := f.Coverage
	if c != nil {
		if !value.Text(c.Evidence) || c.Open == nil || c.Current == nil {
			return "", errors.New("coverage requires both lists and evidence")
		}
		for _, ref := range c.Open {
			if !refs[ref] || i.Sources[ref].Kind != "inline_comment" || i.Sources[ref].Resolved {
				return "", errors.New("open thread outside equivalent unresolved requests")
			}
		}
		for _, ref := range c.Current {
			if !refs[ref] {
				return "", errors.New("current request outside equivalent requests")
			}
		}
	}
	if len(pending) > 0 {
		out["operations"] = pending
		return "recover_required", nil
	}
	if age == 0 {
		out["newCommits"] = 0
		return "recent_request", nil
	}

	if unknown && c == nil {
		return "uncertain_age", nil
	}
	if unknown && (open || len(c.Current) > 0) {
		return "covered_request", nil
	}
	if !inline && !post {
		return "publication_blocked", nil
	}
	if unknown {
		out["unknownAgeFallback"] = true
	} else {
		out["newCommits"] = age
	}
	if !inline {
		if c == nil {
			return "coverage_required", nil
		}
		if open || len(c.Current) > 0 {
			return "covered_request", nil
		}
		loc := f.Location
		if len(loc) != 3 || !value.Text(loc["path"]) || loc["side"] != "RIGHT" || value.Int(loc["line"]) <= 0 || !value.Equal(loc["line"], value.Int(loc["line"])) {
			return "location_required", nil
		}
	}
	source := i.Sources[f.Source]
	if !value.Text(f.Correction) || !i.belongs(source) {
		return "", errors.New("targeted correction and original PR source required")
	}
	body := fmt.Sprintf("Still actionable at [%s](%s/commits/%s): %s\n\nEarlier finding: %s", i.Head[:12], i.PR, i.Head, strings.TrimSpace(f.Correction), source.URL)
	if !inline {
		out["sourceRecord"] = sourceRecord(source)
		out["comment"] = value.Merge(f.Location, value.Map{"body": body})
		return "review_candidate", nil
	}
	if destination.Parent <= 0 || destination.Thread == "" || !i.belongs(destination) {
		return "", errors.New("original inline destination required")
	}
	target := sourceRecord(destination)
	target["thread_id"] = destination.Thread
	out["request"] = value.Map{"pr": i.PR, "head": i.Head, "source": target, "body": body, "kind": "reply-inline", "parent": destination.Parent}
	return "eligible", nil
}

func (i Inspection) belongs(s github.FindingSource) bool {
	base, fragment, ok := strings.Cut(s.URL, "#")
	return ok && value.Text(fragment) && strings.EqualFold(strings.TrimRight(base, "/"), i.PR)
}

func sourceRecord(s github.FindingSource) value.Map {
	return value.Map{"kind": s.Kind, "id": s.ID, "url": s.URL}
}
