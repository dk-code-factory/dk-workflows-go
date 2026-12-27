package decisions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDiscoveryBindsLocalQuestionReferenceToPersistedDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	const marker = "live-fixture.json"
	if err := os.WriteFile(filepath.Join(dir, marker), []byte(`{"version":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", marker)
	git(t, dir, "commit", "-m", "fixture")
	r := Controller{Store: s, Directory: dir, Budget: 12}
	c, err := r.Inventory(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	interval := c.Coverage.Intervals[0]
	proof(t, s, "proof", "code", "A separate scoped commitment")
	existing := decision("d-existing", scoped("src"))
	put(t, s, existing)
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.Candidates[existing.ID] = "accepted"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const label = "live-fixture-version-value-pinned"
	proposal := decision(label, Scope{Statement: "Fixture marker version", Clauses: []Clause{{Paths: []Selector{{Kind: "file", Path: marker}}}}})
	proposal.Constraint = "Keep the fixture metadata version at 1."
	canonical := "d-" + value.MustDigest([]any{interval.ID, label, proposal.Constraint})[:24]
	proofID := "code-" + interval.ID[:24]
	question := Question{
		Kind: "contradiction", Text: "Must the fixture metadata version follow the answer value?",
		Decisions: []string{label, existing.ID}, Proofs: []string{proofID, "decision:" + label, "decision:" + existing.ID},
	}
	questionID := "q-" + value.MustDigest([]any{interval.ID, question.Text})[:24]
	wantDecisions := []string{canonical, existing.ID}
	wantProofs := []string{proofID, "decision:" + canonical, "decision:" + existing.ID}
	rounds := 0
	r.Worker = investigatorFunc(func(_ context.Context, phase string, input value.Map) (value.Map, error) {
		switch phase {
		case "plan-areas":
			return value.Map{"areas": []Area{}}, nil
		case "discover":
			return value.Map{"candidates": []Decision{proposal, proposal}, "boundaries": []Question{question, question}}, nil
		case "origins":
			if d := input["decision"].(Decision); d.Revision != 1 || d.Status != "provisional" {
				t.Fatal("repeat proposal created a stale revision", d)
			}
			return value.Map{"sources": []any{}}, nil
		case "verify":
			return value.Map{"supported": true, "explanation": "Checked the fixture source.", "execution_evidence": "independent-fixture-receipt"}, nil
		case "reconcile":
			return value.Map{"questions": []any{}}, nil
		case "boundary":
			rounds++
			assigned := input["question"].(Question)
			if assigned.ID != questionID || assigned.Kind != question.Kind || !value.Equal(assigned.Decisions, wantDecisions) || !value.Equal(assigned.Proofs, wantProofs) {
				t.Fatalf("lost the original contradiction or canonical links: %+v", assigned)
			}
			return value.Map{"settled": true, "explanation": "Candidate reasoning alone cannot settle the contradiction."}, nil
		default:
			t.Fatalf("unexpected investigation phase %s", phase)
			return nil, nil
		}
	})
	c, err = r.Bootstrap(ctx, "HEAD")
	if err == nil || !strings.Contains(err.Error(), "unresolved decision question "+questionID) || rounds != 3 || c.Coverage.Complete {
		t.Fatalf("contradiction did not remain blocked: rounds=%d err=%v", rounds, err)
	}
	if len(c.Decisions[canonical]) == 0 || len(c.Decisions[label]) != 0 || len(c.Coverage.Questions) != 1 {
		t.Fatal("discovery did not persist exactly the canonical candidate and question")
	}
	stored := c.Coverage.Questions[0]
	if stored.Disposition != "" || !value.Equal(stored.Decisions, wantDecisions) || !value.Equal(stored.Proofs, wantProofs) || question.Decisions[0] != label {
		t.Fatal("discovery changed the question disposition or the worker report", stored)
	}
}

func TestDiscoveryRejectsAliasThatShadowsCatalogDecision(t *testing.T) {
	t.Parallel()
	const label = "d-existing"
	existing := Catalog{Decisions: map[string][]Decision{label: {{ID: label}}}}
	report := value.Map{
		"candidates": []Decision{{ID: label, Constraint: "A different decision"}},
		"boundaries": []Question{{Kind: "intent", Decisions: []string{label}}},
	}
	if _, _, err := BindDiscoveryReport(existing, "fixture-interval", report); err == nil || !strings.Contains(err.Error(), "ambiguous decision reference") {
		t.Fatal("local label stole an existing decision reference", err)
	}
}

func TestDiscoveryRejectsConflictingDuplicateBeforeRecording(t *testing.T) {
	t.Parallel()
	first := decision("same", scoped("src"))
	second := first
	second.Rationale = "A different reason"
	report := value.Map{"candidates": []Decision{first, second}}
	if _, _, err := BindDiscoveryReport(Catalog{}, "interval", report); err == nil || !strings.Contains(err.Error(), "conflicting discovery candidates") {
		t.Fatal("candidate identity collision ignored", err)
	}
}

func TestRepeatedQuestionKeepsSourcedSettlement(t *testing.T) {
	t.Parallel()
	q := Question{Kind: "contradiction", Text: "Which selection?", Decisions: []string{"first"}, Proofs: []string{"proof"}}
	c := Catalog{}
	id := retainQuestion(&c, "", "maintenance-one", q)
	stored := &c.Coverage.Questions[0]
	stored.Disposition = "sourced_revision"
	stored.Proofs = append(stored.Proofs, "decision:second")
	if got := retainQuestion(&c, "", id, q); got != id || len(c.Coverage.Questions) != 1 || c.Coverage.Questions[0].Disposition != "sourced_revision" {
		t.Fatal("replay reopened a settled question", c.Coverage.Questions)
	}
	q.Proofs = nil
	distinct := retainQuestion(&c, "", id, q)
	q.Proofs = []string{}
	if got := retainQuestion(&c, "", id, q); got != distinct || len(c.Coverage.Questions) != 2 {
		t.Fatal("empty proof list generated another question", c.Coverage.Questions)
	}
}
