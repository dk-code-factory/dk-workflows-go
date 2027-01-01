package servicepolicy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IssueSource deliberately excludes comments, timestamps and incidental
// labels. Only the exact issue and its requirements bind a development job.
func IssueSource(repo string, row value.Map) (string, error) {
	number, id := value.Int(row["number"]), value.Int(row["id"])
	expected := fmt.Sprintf("https://%s/issues/%d", repo, number)
	title := value.String(row["title"])
	body, present := row["body"]
	if body == nil {
		body = ""
	}
	text, ok := body.(string)
	if id <= 0 || number <= 0 || row["state"] != "open" || row["pull_request"] != nil || !strings.EqualFold(value.String(row["html_url"]), expected) || !present || !ok || strings.TrimSpace(title) == "" || len(text) > 1<<20 {
		return "", errors.New("invalid or closed issue source")
	}
	return value.MustDigest([]any{expected, id, title, text}), nil
}

func (g Gate) ForIssue(row value.Map, source string) (Gate, error) {
	if !g.ImprovementAllowed(value.String(row["title"])) {
		return Gate{}, errors.New("improvement initiation disabled")
	}
	observed, err := IssueSource(g.repo, row)
	if err != nil || source != observed {
		return Gate{}, errors.New("issue source changed")
	}
	var labels []string
	if value.List(row["labels"]) == nil {
		return Gate{}, errors.New("issue labels unavailable")
	}
	for _, raw := range value.List(row["labels"]) {
		name := value.String(value.Obj(raw)["name"])
		if name == "" {
			return Gate{}, errors.New("invalid issue label")
		}
		labels = append(labels, name)
	}
	g, err = g.ForEvent("issue", labels)
	if err != nil {
		return Gate{}, err
	}
	g.sourceHash = source
	return g, nil
}

func (g Gate) Issue() string {
	if g.event == "issue" {
		return g.sourceHash
	}
	return ""
}

// This marker only narrows intake. Normal issue identity, labels and
// operator permission remain necessary for every issue.
func (g Gate) ImprovementAllowed(title string) bool {
	text, ok := strings.CutPrefix(title, "[coverage/")
	if !ok {
		return true
	}
	topic, _, found := strings.Cut(text, "]")
	p, err := g.Current()
	return found && err == nil && p.Intake["initiate_improvements"] && p.Improvements[topic] == "implement"
}
