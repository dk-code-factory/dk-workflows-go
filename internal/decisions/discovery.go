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
	assigned := make(map[string]int, len(proposed))
	unique := proposed[:0]
	for _, d := range proposed {
		label := d.ID
		d.ID = "d-" + value.MustDigest([]any{intervalID, label, d.Constraint})[:24]
		if index, ok := assigned[d.ID]; ok {
			if !value.Equal(unique[index], d) {
				return nil, nil, fmt.Errorf("conflicting discovery candidates for %q", label)
			}
			continue
		}
		assigned[d.ID] = len(unique)
		unique = append(unique, d)
		if label != "" {
			if _, duplicate := aliases[label]; duplicate {
				aliases[label] = ""
			} else {
				aliases[label] = d.ID
			}
		}
	}
	resolve := func(ref string) (string, error) {
		_, localID := assigned[ref]
		canonical := localID || len(c.Decisions[ref]) > 0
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
		if !value.Text(q.Text) {
			return nil, nil, fmt.Errorf("discovery question %d requires nonempty text", n+1)
		}
		switch q.Kind {
		case "":
			q.Kind = "boundary"
		case "boundary", "intent", "contradiction":
		default:
			return nil, nil, fmt.Errorf("unknown discovery question kind %q", q.Kind)
		}
	}
	return unique, questions, nil
}
