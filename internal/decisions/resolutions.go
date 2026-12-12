package decisions

import (
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func resolutionID(question string) string {
	return "resolution-" + value.Hash([]byte(question))[:24]
}

// Bind answers to semantic decision projections and original proof identities,
// not catalog generations, assessment receipts or routine verification dates.
func questionGoverning(c Catalog, q Question) string {
	decisions, sources := value.Map{}, value.Map{}
	addSource := func(id string) {
		src, ok := c.Sources[id]
		sources[id] = value.Map{"present": ok, "sha256": src.SHA256, "stale": src.Stale, "kind": src.Kind, "author": src.Author}
	}
	addDecision := func(id string) {
		h := c.Decisions[id]
		if len(h) == 0 {
			decisions[id] = nil
			return
		}
		d := h[len(h)-1]
		decisions[id] = AssessmentSubject(d)
		for _, sid := range proofIDs(d) {
			addSource(sid)
		}
	}
	for _, id := range q.Decisions {
		addDecision(id)
	}
	// A conflict link can originate from the decision side of the relation.
	for id, h := range c.Decisions {
		if contains(h[len(h)-1].Conflicts, q.ID) {
			addDecision(id)
		}
	}
	for _, id := range q.Proofs {
		if strings.HasPrefix(id, "decision:") {
			addDecision(strings.TrimPrefix(id, "decision:"))
		} else {
			addSource(id)
		}
	}
	return value.MustDigest(value.Map{"kind": q.Kind, "text": q.Text, "decisions": decisions, "sources": sources})
}

func resolutionCurrent(c Catalog, q Question) bool {
	// Older answers without a binding remain retained, but cannot establish
	// unchanged governing evidence. An explicit new answer can renew them.
	return q.Governing != "" && q.Governing == questionGoverning(c, q) && !c.Sources[q.Source].Stale
}

func staleResolution(c Catalog, id string) bool {
	for _, q := range c.Coverage.Questions {
		if q.Disposition == "user_resolved" && resolutionID(q.ID) == id {
			return !resolutionCurrent(c, q)
		}
	}
	return false
}
