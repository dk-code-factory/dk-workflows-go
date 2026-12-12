package decisions

import (
	"context"
	"strings"
)

type ScopeDocument struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}
type SemanticMatcher func(context.Context, string, []ScopeDocument) ([]string, error)

func scopeDocuments(c Catalog, ids []string) []ScopeDocument {
	docs := []ScopeDocument{}
	for _, id := range ids {
		h := c.Decisions[id]
		d := h[len(h)-1]
		parts := []string{d.Scope.Statement, d.Constraint}
		for _, cl := range d.Scope.Clauses {
			parts = append(parts, cl.Conditions...)
			parts = append(parts, cl.ExcludedConditions...)
			for _, ref := range cl.Areas {
				history := c.Areas[ref.ID]
				if ref.Revision > 0 && ref.Revision <= len(history) {
					a := history[ref.Revision-1]
					parts = append(parts, "Area: "+a.Name, "Boundary description: "+a.Description, "Aliases: "+strings.Join(a.Aliases, ", "), "Includes behavior: "+strings.Join(a.Includes, "; "), "Commonly confused behavior outside boundary: "+strings.Join(a.ConfusedWith, "; "))
				}
			}
		}
		text := strings.Join(parts, "\n")
		for len(text) > 0 {
			end := len(text)
			if end > 6000 {
				end = 6000
			}
			docs = append(docs, ScopeDocument{ID: id, Text: strings.ToValidUTF8(text[:end], "")})
			text = text[end:]
		}
	}
	return docs
}
func (s *Store) semantic(ctx context.Context, c Catalog, q Query, start, end int) (map[string]bool, bool, error) {
	if q.Query == "" {
		return nil, true, nil
	}
	if s.Semantic == nil {
		return nil, false, nil
	}
	ids := orderedIDs(c, q)
	if end > len(ids) {
		end = len(ids)
	}
	matches, err := s.Semantic(ctx, q.Query, scopeDocuments(c, ids[start:end]))
	if err != nil {
		return nil, false, err
	}
	valid, out := map[string]bool{}, map[string]bool{}
	for _, id := range ids[start:end] {
		valid[id] = true
	}
	for _, id := range matches {
		if valid[id] {
			out[id] = true
		}
	}
	return out, true, nil
}
