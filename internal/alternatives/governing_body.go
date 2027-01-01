package alternatives

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// GoverningBody removes only a contiguous chain of verified, bounded
// alternatives edits. External PR text remains part of the assessment.
func GoverningBody(j publication.Journal, pr, path, body, heading string) (string, error) {
	op, err := j.Load(path)
	if err != nil {
		return "", err
	}
	before, after, ok := decisionTransition(op, pr, heading)
	if !ok {
		return "", errors.New("verified alternatives-only body edit required")
	}
	if body != after {
		return body, nil
	}
	operations, err := j.Operations(pr)
	if err != nil {
		return "", err
	}
	previous := map[string]string{}
	ambiguous := map[string]bool{}
	for _, candidate := range operations {
		prior, next, ok := decisionTransition(candidate, pr, heading)
		if !ok || prior == next {
			continue
		}
		if old, exists := previous[next]; exists && old != prior {
			ambiguous[next] = true
		}
		previous[next] = prior
	}
	visited := map[string]bool{}
	for {
		if visited[before] || ambiguous[before] {
			return "", errors.New("ambiguous or circular alternatives edit history")
		}
		visited[before] = true
		prior, exists := previous[before]
		if !exists {
			return before, nil
		}
		before = prior
	}
}

func decisionTransition(op value.Map, pr, heading string) (string, string, bool) {
	req := value.Obj(op["request"])
	expected, approved := value.Obj(req["expected"]), value.Obj(req["approved"])
	fields := value.Obj(approved["fields"])
	before, bok := expected["body"].(string)
	after, aok := fields["body"].(string)
	receipt := value.Obj(op["receipt"])
	if !bok || !aok || len(fields) != 1 || op["status"] != "verified" || req["kind"] != "edit-pr" || approved["kind"] != "edit-pr" || !strings.EqualFold(pr, value.String(req["target"])) || !strings.EqualFold(pr, value.String(approved["pr"])) || expected["url"] != approved["pr"] || receipt["url"] != approved["pr"] || receipt["title"] != expected["title"] || receipt["body"] != after {
		return "", "", false
	}
	parent, err := decisions.DecisionSection(after, heading)
	if err != nil || parent == nil {
		return "", "", false
	}
	part, err := subsection(after, parent)
	if err != nil || part == nil {
		return "", "", false
	}
	rendered := strings.Trim(after[part.Content:part.End], "\r\n")
	name := strings.Join(strings.Fields(part.Title), " ")
	rebuilt, err := replaceNamedDecision(before, heading, rendered, name)
	return before, after, err == nil && rebuilt == after
}
