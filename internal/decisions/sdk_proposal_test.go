package decisions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dkropachev/universal-ai-sdk/data"
)

// A proposal references a Go-owned decision. Neither SDK records nor approvals
// are input to the authoritative store.
type decisionRef struct {
	Subject      string `json:"subject"`
	Verification string `json:"verification"`
}

func TestSDKDecisionProposalBoundary(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	s, _ := fixture(t)
	const quote = "Keep the routing choice for this directory"
	proof(t, s, "proof", "maintainer", quote)
	d := decision("routing", scoped("src"))
	d.Status, d.Verification, d.VerifiedAt = "confirmed", "assessment-routing", now()
	ref := decisionRef{AssessmentSubject(d), d.Verification}
	_, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Assessments[d.Verification] = Assessment{Decision: d.ID, Supported: true, Explanation: "Independent fixture review", Execution: "native-verifier", At: d.VerifiedAt, AuthoritySource: "proof", AuthorityQuote: quote, Subject: ref.Subject}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, d)
	before, err := s.Read("")
	if err != nil {
		t.Fatal(err)
	}
	store, err := data.NewMemoryStore(data.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	catalog, err := data.New(data.Options{Store: store, Namespace: "decision-evaluation"})
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	text := map[string]any{"type": "string", "minLength": 1}
	contract, err := data.JSONContract[decisionRef]("decision/v1", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"subject", "verification"}, "properties": map[string]any{"subject": text, "verification": text}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard := data.GuardFunc[string, decisionRef](func(ctx context.Context, r data.ReviewRequest[string, decisionRef]) (data.ReviewDecision, error) {
		reject := data.ReviewDecision{Kind: data.Reject, Reason: "missing independent verification"}
		if len(r.Proposal.Changes) != 1 {
			return reject, nil
		}
		change := r.Proposal.Changes[0]
		if change.Record == nil || change.Key != d.ID {
			return reject, nil
		}
		candidate := change.Record.Value
		assessment, ok := before.Assessments[candidate.Verification]
		if !ok || assessment.Decision != change.Key || !assessment.Supported || assessment.Execution == "" {
			return reject, nil
		}
		if candidate.Subject != assessment.Subject {
			current, err := r.Current.Get(ctx, d.ID)
			if err != nil {
				return reject, err
			}
			return data.ReviewDecision{Kind: data.ReportConflict, Conflicts: []data.Conflict{{ID: "subject", Reason: "assessment no longer covers subject", Records: []data.ConflictRecord{{ID: current.ID, Revision: current.Revision}}}}}, nil
		}
		return data.ReviewDecision{Kind: data.Accept}, nil
	})
	p, err := data.Define(catalog, data.PipelineSpec[string, decisionRef]{ID: "decisions", Name: "Decision references", Revision: "1", Key: data.StringKey(), Contract: contract, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	if err = catalog.Start(ctx); err != nil {
		t.Fatal(err)
	}
	instance, err := p.For(before.Repository)
	if err != nil {
		t.Fatal(err)
	}
	proposal := func(key string, revision uint64, v decisionRef) data.Proposal[decisionRef] {
		record := data.Record[decisionRef]{Key: d.ID, Title: d.ID, Context: d.Constraint, Value: v}
		return data.Proposal[decisionRef]{RequestKey: key, Changes: []data.Change[decisionRef]{{Kind: data.Put, Key: d.ID, ExpectedRevision: revision, Record: &record}}}
	}
	submit := func(input data.Proposal[decisionRef], want data.ProposalStatus) data.ProposalState[decisionRef] {
		t.Helper()
		receipt, err := instance.Submit(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		state, err := instance.WaitProposal(ctx, receipt.ID)
		if err != nil || state.Status != want {
			t.Fatalf("want %s, got %+v, %v", want, state, err)
		}
		return state
	}
	submit(proposal("self", 0, decisionRef{ref.Subject, "producer"}), data.Rejected)
	verified := proposal("verified", 0, ref)
	first := submit(verified, data.Published)
	if replay := submit(verified, data.Published); replay.Submission.ID != first.Submission.ID {
		t.Fatal("replay created another proposal")
	}
	if _, err = instance.Submit(ctx, proposal("stale", 0, ref)); !errors.Is(err, data.ErrConflict) {
		t.Fatal("stale revision", err)
	}
	changed := d
	changed.Scope = scoped("other")
	changed.Supersedes = []string{"previous"}
	conflict := submit(proposal("scope", 1, decisionRef{AssessmentSubject(changed), ref.Verification}), data.Conflicted)
	c := conflict.Decision.Conflicts[0]
	if len(c.Records) != 1 || c.Records[0].Revision != 1 {
		t.Fatal(c)
	}
	if _, err = instance.Approve(ctx, data.Approval{RequestKey: "override", ProposalID: conflict.Submission.ID, ProposalRevision: 1, Actor: "host", Reason: "simulate SDK-only override", ExpiresAt: time.Now().Add(time.Hour), Conflicts: []data.ConflictRef{{ID: c.ID, Records: c.Records}}}); err != nil {
		t.Fatal(err)
	}
	if state, err := instance.WaitProposal(ctx, conflict.Submission.ID); err != nil || state.Status != data.Published {
		t.Fatal(state, err)
	}
	changed.Revision++
	if _, err = s.PutDecision(ctx, "", changed); err == nil || !strings.Contains(err.Error(), "authoritative revision evidence") {
		t.Fatal("missing scope authority", err)
	}
	changed.RevisionSource, changed.RevisionQuote = "proof", quote
	if _, err = s.PutDecision(ctx, "", changed); err == nil || !strings.Contains(err.Error(), "independent assessment evidence") {
		t.Fatal("old verification reused after subject change", err)
	}
	after, err := s.Read("")
	if err != nil || Snapshot(before) != Snapshot(after) {
		t.Fatal("authoritative catalog or coverage changed", err)
	}
}
