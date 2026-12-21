package decisions

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type boundaryLinkedProof struct {
	ID    string   `json:"id"`
	Roles []string `json:"roles"`
	Stale bool     `json:"stale,omitempty"`
}

type boundaryAreaAnchor struct {
	Area AreaRef `json:"area"`
	Path string  `json:"path"`
}

// boundaryInput leaves the original question intact. Catalog references point
// to locators, while proof reads require actual captured source IDs.
func boundaryInput(c Catalog, q Question) value.Map {
	direct := make(map[string]bool)
	decisions := slices.Clone(q.Decisions)
	areas := make(map[string]map[int]bool)
	for _, handle := range q.Proofs {
		if _, captured := c.Sources[handle]; captured {
			direct[handle] = true
		} else if id, found := strings.CutPrefix(handle, "area:"); found {
			areas[id] = make(map[int]bool)
		} else if id, found := strings.CutPrefix(handle, "decision:"); found {
			decisions = append(decisions, id)
		}
	}
	// Older questions sometimes name an area only in the text. Keep exact
	// catalog IDs as locators, with priority for any original typed reference.
	textAreas := make(map[string]bool)
	for _, id := range strings.FieldsFunc(q.Text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune("_.-/\\", r)
	}) {
		if len(c.Areas[id]) > 0 && areas[id] == nil {
			areas[id] = make(map[int]bool)
			textAreas[id] = true
		}
	}
	primary := make([]string, 0, len(direct))
	for id := range direct {
		primary = append(primary, id)
	}
	slices.Sort(primary)
	slices.Sort(decisions)
	linked := make(map[string]boundaryLinkedProof)
	for _, id := range slices.Compact(decisions) {
		history := c.Decisions[id]
		if len(history) == 0 {
			continue
		}
		d := history[len(history)-1]
		for _, clause := range d.Scope.Clauses {
			for _, area := range clause.Areas {
				if revisions := areas[area.ID]; revisions != nil {
					revisions[area.Revision] = true
				}
			}
		}
		for role, ids := range map[string][]string{"supporting": d.Sources, "counterevidence": d.Counterevidence, "historical": d.HistoricalSources} {
			for _, id := range ids {
				source, captured := c.Sources[id]
				if !captured || direct[id] {
					continue
				}
				proof := linked[id]
				proof.ID, proof.Stale = id, source.Stale
				if !slices.Contains(proof.Roles, role) {
					proof.Roles = append(proof.Roles, role)
				}
				linked[id] = proof
			}
		}
	}
	proofs := make([]boundaryLinkedProof, 0, len(linked))
	for _, proof := range linked {
		slices.Sort(proof.Roles)
		proofs = append(proofs, proof)
	}
	slices.SortFunc(proofs, func(a, b boundaryLinkedProof) int {
		freshA := !a.Stale && slices.Contains(a.Roles, "supporting")
		freshB := !b.Stale && slices.Contains(b.Roles, "supporting")
		if freshA != freshB {
			if freshA {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	uniqueAnchors := make(map[boundaryAreaAnchor]bool)
	for id, revisions := range areas {
		history := c.Areas[id]
		if len(revisions) == 0 && len(history) > 0 {
			// An unversioned area locator follows the ordinary catalog read.
			revisions[history[len(history)-1].Revision] = true
		}
		for _, a := range history {
			if !revisions[a.Revision] {
				continue
			}
			for _, path := range a.Anchors {
				if relative(path) {
					uniqueAnchors[boundaryAreaAnchor{Area: AreaRef{ID: id, Revision: a.Revision}, Path: path}] = true
				}
			}
		}
	}
	anchors := make([]boundaryAreaAnchor, 0, len(uniqueAnchors))
	for anchor := range uniqueAnchors {
		anchors = append(anchors, anchor)
	}
	slices.SortFunc(anchors, func(a, b boundaryAreaAnchor) int {
		if textAreas[a.Area.ID] != textAreas[b.Area.ID] {
			if textAreas[a.Area.ID] {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.Area.ID, b.Area.ID), cmp.Compare(a.Area.Revision, b.Area.Revision), cmp.Compare(a.Path, b.Path))
	})
	primary, morePrimary := boundedBoundaryItems(primary)
	proofs, moreProofs := boundedBoundaryItems(proofs)
	anchors, moreAnchors := boundedBoundaryItems(anchors)
	return value.Map{
		"question": q, "proof_handles": primary, "linked_proofs": proofs, "area_anchors": anchors,
		"more_context": morePrimary || moreProofs || moreAnchors,
		"instruction":  "Investigate only this connected question with source tools. Read proof_handles and linked_proofs IDs with read_decision_proof. Area and decision references in the original question are catalog locators, not source handles. To read an area anchor, call decision_source with its exact repository-relative path and offset 0. Paths and catalog links do not establish scope or authority. Check counterevidence independently and use stale or historical sources as past evidence. When more_context is true, these lists are partial. Report incomplete if required evidence remains inaccessible. Return settled boolean, explanation and sources. A material contradiction requires explicit authoritative resolution. Missing intent remains provisional. Do not override or broaden scope.",
	}
}

// Bound each list separately so a long proof list cannot hide the area locators.
func boundedBoundaryItems[T any](items []T) ([]T, bool) {
	const maxBytes = 2048
	used := 2 // Array brackets.
	for i, item := range items {
		data, _ := value.Canonical(item)
		if i != 0 {
			used++ // Comma.
		}
		used += len(data)
		if used > maxBytes {
			return items[:i], true
		}
	}
	return items, false
}
