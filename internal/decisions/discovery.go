package decisions

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// BindDiscoveryReport derives the persisted candidate IDs and binds questions
// to them or to exact existing catalog decisions. The worker report is left
// intact for native receipt validation and reuse.
func BindDiscoveryReport(c Catalog, intervalID string, report value.Map) ([]Decision, []Question, error) {
	if intervalID == "" {
		return nil, nil, errors.New("discovery requires an assigned interval ID")
	}
	var proposed []Decision
	raw, err := json.Marshal(report["candidates"])
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(raw, &proposed); err != nil || report["candidates"] == nil {
		return nil, nil, errors.New("discovery needs explicit candidates array")
	}
	var questions []Question
	if boundaries := report["boundaries"]; boundaries != nil {
		raw, err := json.Marshal(boundaries)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, &questions); err != nil {
			return nil, nil, err
		}
	}
	aliases := make(map[string]string, len(proposed))
	assigned := make(map[string]bool, len(proposed))
	for n := range proposed {
		d := &proposed[n]
		label := d.ID
		d.ID = "d-" + value.MustDigest([]any{intervalID, label, d.Constraint})[:24]
		assigned[d.ID] = true
		if label != "" {
			if _, duplicate := aliases[label]; duplicate {
				aliases[label] = ""
			} else {
				aliases[label] = d.ID
			}
		}
	}
	resolve := func(ref string) (string, error) {
		canonical := assigned[ref] || len(c.Decisions[ref]) > 0
		if id, local := aliases[ref]; local {
			if id == "" || (canonical && id != ref) {
				return "", fmt.Errorf("ambiguous decision reference %q", ref)
			}
			return id, nil
		}
		if !canonical {
			return "", fmt.Errorf("unknown decision reference %q", ref)
		}
		return ref, nil
	}
	for n := range questions {
		q := &questions[n]
		for i, ref := range q.Decisions {
			id, err := resolve(ref)
			if err != nil {
				return nil, nil, fmt.Errorf("discovery question %d: %w", n+1, err)
			}
			q.Decisions[i] = id
		}
		for i, proof := range q.Proofs {
			if ref, decisionProof := strings.CutPrefix(proof, "decision:"); decisionProof {
				id, err := resolve(ref)
				if err != nil {
					return nil, nil, fmt.Errorf("discovery question %d proof: %w", n+1, err)
				}
				q.Proofs[i] = "decision:" + id
			}
		}
	}
	return proposed, questions, nil
}
