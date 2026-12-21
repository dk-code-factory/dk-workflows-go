package decisions

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBootstrapBoundarySuppliesLinkedProofAndExactAreaAnchors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	const path = "answer_test.go"
	const source = "package fixture\n\nfunc TestFixtureRound() {}\n"
	if err := os.WriteFile(filepath.Join(dir, path), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", path)
	git(t, dir, "commit", "-m", "Fixture source")
	r := Controller{Store: s, Directory: dir, Budget: 3}
	c, err := r.Inventory(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.Capture(ctx, Source{ID: "linked-test-proof", Kind: "code", Path: path, Commit: c.Coverage.Commit,
		End: len(source), Author: "git-blob", CheckedAt: "2026-12-11T12:00:00Z"}, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.Capture(ctx, Source{ID: "stale-claim", Kind: "maintainer", Author: "github:42", Stale: true,
		CheckedAt: "2026-12-11T12:00:00Z"}, []byte("An older conflicting explanation"))
	if err != nil {
		t.Fatal(err)
	}
	area := Area{ID: "ci-round", Revision: 1, Name: "CI round", Description: "The original CI validation",
		Includes: []string{"Fixture round"}, ConfusedWith: []string{}, Anchors: []string{path, path}}
	if _, err := s.PutArea(ctx, "", area); err != nil {
		t.Fatal(err)
	}
	ref := AreaRef{ID: area.ID, Revision: area.Revision}
	area.Revision, area.Anchors = 2, []string{"new_anchor.go"}
	if _, err := s.PutArea(ctx, "", area); err != nil {
		t.Fatal(err)
	}
	d := decision("fixture-answer", scoped("src"))
	d.Scope.Clauses[0].Areas = []AreaRef{ref}
	d.Sources = []string{current.ID}
	d.Counterevidence, d.HistoricalSources = []string{old.ID}, []string{old.ID}
	put(t, s, d)
	legacy := Question{Kind: "intent", ID: "q-legacy", Text: "What did TestFixtureRound originally assert in ci-round?",
		Decisions: []string{d.ID, d.ID}, Proofs: []string{"area:ci-round", "area:ci-round"}}
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.PlanPages = 1
		c.Coverage.Intervals[0].Disposition = "discovered"
		c.Coverage.Candidates[d.ID] = "accepted"
		c.Coverage.Questions = []Question{legacy}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rounds := 0
	r.Worker = investigatorFunc(func(ctx context.Context, phase string, input value.Map) (value.Map, error) {
		want := legacy
		want.Rounds = rounds
		rounds++
		if phase != "boundary" || !value.Equal(input["question"], want) || !value.Equal(input["proof_handles"], []string{}) || input["more_context"] != false {
			t.Fatalf("changed the original question or gave a non-source handle to the proof reader: %v", input)
		}
		proofs := []boundaryLinkedProof{{ID: current.ID, Roles: []string{"supporting"}}, {ID: old.ID, Roles: []string{"counterevidence", "historical"}, Stale: true}}
		if !value.Equal(input["linked_proofs"], proofs) || !value.Equal(input["area_anchors"], []boundaryAreaAnchor{{Area: ref, Path: path}}) {
			t.Fatalf("missing linked proof, exact area revision or historical context: %v", input)
		}
		reader := Evidence{Store: s, Directory: dir}
		page, err := reader.Proof(proofs[0].ID, 0)
		b, decodeErr := base64.StdEncoding.DecodeString(value.String(page["data"]))
		if err != nil || decodeErr != nil || string(b) != source || !value.Equal(page["source"], current) {
			t.Fatal("captured test is unavailable through the supplied source handle", err, decodeErr)
		}
		return value.Map{"settled": false, "explanation": "The current test is readable. Its historical intent is unknown."}, nil
	})
	c, err = r.Bootstrap(ctx, "HEAD")
	if err != nil || !c.Coverage.Complete || rounds != 3 || len(c.Coverage.Questions) != 1 {
		t.Fatal("the boundary did not follow the ordinary three-round path", rounds, err)
	}
	got := c.Coverage.Questions[0]
	if got.Disposition != "provisional" || got.Source != "" || !value.Equal(got.Proofs, legacy.Proofs) ||
		!value.Equal(c.Decisions[d.ID], []Decision{d}) || !value.Equal(c.Sources[current.ID], current) || !value.Equal(c.Sources[old.ID], old) {
		t.Fatal("locator context changed the stored question, decision, or proof", got)
	}
}

func TestBoundaryContextFindsExactAreaLocatorsInLegacyQuestions(t *testing.T) {
	t.Parallel()
	c := Catalog{Sources: map[string]Source{"sentinel-proof": {ID: "sentinel-proof", Path: "sentinel.txt"}},
		Areas: map[string][]Area{
			"pr-ci-workflow":          {{Revision: 1, Anchors: []string{".github/workflows/fixture.yml"}}},
			"remote-round-validation": {{Revision: 1, Anchors: []string{"old_test.go"}}, {Revision: 2, Anchors: []string{"answer_test.go"}}},
			"round-validation":        {{Revision: 1, Anchors: []string{"suffix.go"}}},
			"pr-ci":                   {{Revision: 1, Anchors: []string{"prefix.go"}}},
			"unrelated":               {{Revision: 1, Anchors: []string{"foreign.go"}}},
		}}
	q := Question{ID: "q-sentinel", Kind: "boundary", Proofs: []string{"sentinel-proof"},
		Text: "Which component reads sentinel.txt? Investigate the pr-ci-workflow and remote-round-validation areas. " +
			"Compare `remote-round-validation` and ignore unregistered unrelated.extra, pre_unrelated, unrelated-new, αunrelated and src/unrelated."}
	input := boundaryInput(c, q)
	want := []boundaryAreaAnchor{{Area: AreaRef{ID: "pr-ci-workflow", Revision: 1}, Path: ".github/workflows/fixture.yml"},
		{Area: AreaRef{ID: "remote-round-validation", Revision: 2}, Path: "answer_test.go"}}
	if !value.Equal(input["question"], q) || !value.Equal(input["proof_handles"], q.Proofs) ||
		!value.Equal(input["linked_proofs"], []boundaryLinkedProof{}) || input["more_context"] != false ||
		!value.Equal(input["area_anchors"], want) || !value.Equal(input, boundaryInput(c, q)) {
		t.Fatal("legacy area text should give exact deterministic locators while preserving the original question and proofs", input)
	}
	for n := range 100 {
		area := c.Areas["pr-ci-workflow"][0]
		area.Anchors = append(area.Anchors, fmt.Sprintf("additional-long-fixture-anchors/record-%03d.txt", n))
		c.Areas["pr-ci-workflow"][0] = area
	}
	q.Proofs = []string{"sentinel-proof", "area:remote-round-validation"}
	input = boundaryInput(c, q)
	anchors := input["area_anchors"].([]boundaryAreaAnchor)
	if input["more_context"] != true || len(anchors) == 0 || anchors[0] != want[1] {
		t.Fatal("additional inferred locators must not displace an explicit locator when the anchors section fills", input)
	}
}

func TestBoundaryContextBoundsAndDeduplicatesRelatedEvidence(t *testing.T) {
	t.Parallel()
	c := Catalog{Sources: map[string]Source{"explicit": {ID: "explicit"}, "unrelated": {ID: "unrelated"}},
		Decisions: map[string][]Decision{}, Areas: map[string][]Area{}}
	related := Decision{ID: "related", Sources: []string{"explicit"}}
	for n := range 160 {
		id := fmt.Sprintf("proof-%03d", n)
		c.Sources[id] = Source{ID: id}
		related.Sources = append(related.Sources, id, id)
	}
	c.Decisions[related.ID] = []Decision{related}
	c.Decisions["unrelated"] = []Decision{{ID: "unrelated", Sources: []string{"unrelated"}}}
	c.Areas["scope"] = []Area{{ID: "scope", Revision: 1, Anchors: []string{"answer_test.go", "answer_test.go"}}}
	c.Areas["unrelated"] = []Area{{ID: "unrelated", Revision: 1, Anchors: []string{"foreign.go"}}}
	q := Question{ID: "q-linked", Proofs: []string{"decision:related", "area:scope", "explicit", "explicit", "unknown"}}
	input := boundaryInput(c, q)
	proofs := input["linked_proofs"].([]boundaryLinkedProof)
	if !value.Equal(input["question"], q) || !value.Equal(input["proof_handles"], []string{"explicit"}) ||
		!value.Equal(input["area_anchors"], []boundaryAreaAnchor{{Area: AreaRef{ID: "scope", Revision: 1}, Path: "answer_test.go"}}) ||
		input["more_context"] != true || len(proofs) == 0 || len(proofs) >= 160 || !value.Equal(input, boundaryInput(c, q)) {
		t.Fatal("context let unrelated or excessive evidence through, or hid truncation", input)
	}
	encoded, err := value.Canonical(proofs)
	if err != nil || len(encoded) > 2048 {
		t.Fatal("linked proof section exceeds its delivery bound", len(encoded), err)
	}
	for n, p := range proofs {
		if p.ID != fmt.Sprintf("proof-%03d", n) || !value.Equal(p.Roles, []string{"supporting"}) {
			t.Fatal("linked proof list changed order, duplicated evidence, or assigned the wrong role", p)
		}
	}
}
