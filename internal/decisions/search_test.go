package decisions

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAreaAndQuerySignalsRemainIndependent(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	_, err := s.Update(t.Context(), "", func(c *Catalog) error {
		for _, id := range []string{"storage", "routing"} {
			c.Areas[id] = []Area{{ID: id, Revision: 1, Name: id, Aliases: []string{"alias-" + id}}}
		}
		for _, id := range []string{"storage", "routing", "both"} {
			refs := []AreaRef{{ID: id, Revision: 1}}
			if id == "both" {
				refs = []AreaRef{{ID: "storage", Revision: 1}, {ID: "routing", Revision: 1}}
			}
			c.Decisions[id] = []Decision{decision(id, Scope{Statement: "Requests", Clauses: []Clause{{Areas: refs}}})}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q := Query{Areas: []string{"storage"}, Query: "routing", Intersection: true}
	page, err := s.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	if hits := page["matches"].([]Match); len(hits) != 1 || hits[0].ID != "both" {
		t.Fatal("cross-satisfied intersection", hits)
	}
	selected, err := s.Resolve(q)
	if err != nil || selected["count"] != 1 {
		t.Fatal("resolution lost intersection", selected, err)
	}
	q.Intersection = false
	page, err = s.Search(q)
	if err != nil {
		t.Fatal(err)
	}
	hits := page["matches"].([]Match)
	if len(hits) != 3 {
		t.Fatal("union lost a match", hits)
	}
	for _, hit := range hits {
		if hit.ID == "storage" && contains(hit.Reasons, "bounded scope/condition text match") {
			t.Fatal("area-only hit claimed a text match", hit)
		}
	}
}

func TestScopeChunksAndPreviewsKeepWholeRunes(t *testing.T) {
	t.Parallel()
	d := decision("d", scoped("src"))
	d.Scope.Statement = strings.Repeat("x", 5999) + "界" + strings.Repeat("文", 2200)
	c := Catalog{Decisions: map[string][]Decision{d.ID: {d}}}
	var text strings.Builder
	for _, doc := range scopeDocuments(c, []string{d.ID}) {
		if len(doc.Text) > 6000 || !utf8.ValidString(doc.Text) {
			t.Fatal("invalid fragment", len(doc.Text))
		}
		text.WriteString(doc.Text)
	}
	if text.String() != d.Scope.Statement+"\n"+d.Constraint {
		t.Fatal("scope fragmentation lost text")
	}
	for _, input := range []string{"1234567 abcàtail", "1234567\u2003" + strings.Repeat("x", 40)} {
		if got := clip(input, 12); got != "1234567…" {
			t.Fatal("invalid word boundary", got)
		}
	}
	if got := clip(strings.Repeat("文", 20), 8); got != "文文…" {
		t.Fatal("invalid rune boundary", got)
	}
}

func TestFindStatementsPaginatesEscapedSnippets(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	want := []string{"a", "b", "c", "d", "e"}
	for _, id := range want {
		src := Source{ID: id, Kind: "comment", URL: "https://github.com/owner/repo/pull/1", Author: "github:42", CheckedAt: now()}
		if _, err := s.Capture(t.Context(), src, []byte("routing "+strings.Repeat("<&>", 200))); err != nil {
			t.Fatal(err)
		}
	}
	got := []string{}
	for {
		page, err := (Evidence{Store: s}).FindStatements(t.Context(), 1, "routing", len(got))
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(page)
		hits := page["matches"].([]value.Map)
		if len(encoded) > PageBytes || len(hits) == 0 {
			t.Fatal("invalid page size", len(encoded), len(hits))
		}
		for _, hit := range hits {
			got = append(got, value.String(hit["source"]))
		}
		if next, ok := page["next_offset"]; !ok {
			break
		} else if next != len(got) || len(got) >= len(want) {
			t.Fatal("invalid continuation", next, got)
		}
	}
	if !value.Equal(got, want) {
		t.Fatal("missing or duplicated hit", got)
	}
}
