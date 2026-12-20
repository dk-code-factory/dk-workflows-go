package workflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestReconciledProofCreatesIndependentAssessmentInOriginalCycle(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"recorded", "recorded provisional", "legacy", "legacy unrelated change", "legacy active claim"} {
		t.Run(mode, func(t *testing.T) {
			testAssessmentGeneration(t, mode)
		})
	}
}

func testAssessmentGeneration(t *testing.T, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	for _, args := range [][]string{
		{"init"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "Fixture"},
	} {
		if _, err := tasks.Git(ctx, checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	store, err := decisions.New(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	provisional := mode == "recorded provisional"
	proofKind := "maintainer"
	proofText := "Keep the verified ordering."
	if provisional {
		proofKind = "code"
		proofText = "return stableOrder(values)"
	}
	for _, id := range []string{"original-proof", "additional-proof"} {
		if _, err := store.Capture(ctx, decisions.Source{
			ID: id, Kind: proofKind, Author: "fixture", CheckedAt: "2026-12-20T00:00:00Z",
		}, []byte(proofText)); err != nil {
			t.Fatal(err)
		}
	}
	const id = "d-ordered"
	candidate := decisions.Decision{
		ID: id, Revision: 1, Constraint: "Preserve ordering.", Rationale: "Order affects output.",
		UnsafeSimplification: "Remove ordering.", Consequence: "Output changes.", Status: "provisional",
		Scope: decisions.Scope{Statement: "Ordered code", Clauses: []decisions.Clause{{
			Paths: []decisions.Selector{{Kind: "file", Path: "ordered.go"}},
		}}},
		Sources: []string{"original-proof"}, DiscoveredAt: "2026-12-20T00:00:00Z",
	}
	controller := decisions.Controller{Store: store, Directory: checkout, Budget: 3}
	if _, err := controller.Inventory(ctx, "HEAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, "", func(c *decisions.Catalog) error {
		c.Decisions[id] = []decisions.Decision{candidate}
		c.Coverage.Candidates[id] = "origins"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runtimeResource := filepath.Join(loc.Home, "runtime")
	const originalRuntime = "original runtime bytes"
	if err := os.WriteFile(runtimeResource, []byte(originalRuntime), 0600); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	terminal := map[string]string{}
	interrupt := false
	provider := agents.Codex
	if mode != "recorded" {
		provider = agents.Claude
	}
	base := &SDKWorker{
		Provider: provider, Model: "fixture-model", Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(_ context.Context, request agents.Request) (agents.Response, error) {
			prompt, err := value.Object([]byte(request.Prompt))
			if err != nil {
				return agents.Response{}, err
			}
			phase := strings.TrimPrefix(value.String(prompt["role"]), "repository-decision-")
			input := value.Obj(prompt["inputs"])
			generation := value.String(input["assessment_generation"])
			key := phase
			if generation != "" {
				key += "-successor"
			}
			calls[key]++
			report := value.Map{"complete": true, "summary": "Fixture assessment.", "findings": []any{}, "evidence": []any{}}
			switch phase {
			case "origins":
				report["sources"] = []any{}
			case "verify":
				decision := value.Obj(input["decision"])
				if got := len(value.List(decision["sources"])); (generation == "" && got != 1) || (generation != "" && got != 2) {
					return agents.Response{}, fmt.Errorf("unexpected proof set for %s: %d", key, got)
				}
				if !value.Equal(input["stale_supporting_sources"], []string{}) {
					return agents.Response{}, fmt.Errorf("current sources were assigned for replacement: %v", input["stale_supporting_sources"])
				}
				for _, instruction := range []string{
					"A completed verification can find no authoritative statement", "leave historical intent provisional",
					"the same proof when it is current and sufficient", "Set complete=false if required evidence is inaccessible",
				} {
					if !strings.Contains(request.Agent.Instructions, instruction) {
						return agents.Response{}, fmt.Errorf("verify assignment lacks %q", instruction)
					}
				}
				if !strings.HasPrefix(value.String(input["supersession_instruction"]), "If you find an explicit authoritative statement, quote it completely") ||
					!strings.Contains(value.String(input["replacement_instruction"]), "only after newly captured current evidence") {
					return agents.Response{}, fmt.Errorf("verify assignment changed the quote or stale-source replacement requirements")
				}
				report["supported"], report["explanation"] = true, "Independently checked the supplied proof."
				if !provisional {
					report["authority_source"], report["authority_quote"] = "original-proof", "Keep the verified ordering."
				}
			case "reconcile":
				report["questions"] = []any{}
				if generation == "" {
					report["sources"] = []string{"additional-proof"}
				}
			default:
				return agents.Response{}, fmt.Errorf("unexpected phase %s", phase)
			}
			if provider == agents.Claude {
				delete(report, "findings")
				delete(report, "evidence")
				raw, err := value.Canonical(report)
				return agents.Response{Text: string(raw), Structured: raw}, err
			}
			raw, err := value.Canonical(report)
			return agents.Response{Text: string(raw)}, err
		}),
		OnResult: func(request Request, result agents.Result) error {
			terminal[request.ID] = result.TaskID
			if interrupt && request.Role == "repository-decision-verify" &&
				value.Text(request.Inputs["assessment_generation"]) {
				interrupt = false
				// Change a captured resource after the terminal receipt to leave
				// the successor's exact claim active for explicit recovery.
				return os.WriteFile(runtimeResource, []byte("changed runtime bytes"), 0600)
			}
			return nil
		},
	}
	worker := &DecisionInvestigator{
		Base: base, Store: store, Locations: loc, Directory: checkout, runtimeResource: runtimeResource,
		Start: tasks.StartOptions{Run: "run", Cycle: "cycle", Limits: value.Map{"review_cycles": 1}},
	}
	controller.Worker = worker
	if _, err := controller.Bootstrap(ctx, "HEAD"); err == nil || !strings.Contains(err.Error(), "investigation budget exhausted") {
		t.Fatal("expected re-verification to use the existing investigation budget", err)
	}
	checkpoint, err := store.Read("")
	if err != nil {
		t.Fatal(err)
	}
	generation := checkpoint.Coverage.AssessmentGenerations[id]
	prior := checkpoint.Decisions[id][len(checkpoint.Decisions[id])-1]
	if generation == "" || prior.Status != "provisional" || checkpoint.Coverage.Candidates[id] != "verify" ||
		checkpoint.Assessments[prior.Verification].Subject == decisions.AssessmentSubject(prior) {
		t.Fatal("reconciliation did not durably require fresh verification", generation, prior, checkpoint.Coverage.Candidates)
	}
	checkpointHash := decisions.Snapshot(checkpoint)
	input := value.Map{"decision": prior}
	initialID := investigationID("verify", input)
	originalPath := filepath.Join(loc.Home, ".local/state/dk-workflows/v2/native-results", terminal[initialID]+".json")
	originalReceipt, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(mode, "legacy") {
		// An old binary had already committed reconciliation and left the
		// candidate provisional in verify, with the original task completed.
		checkpoint, err = store.Update(ctx, "", func(c *decisions.Catalog) error {
			c.Coverage.AssessmentGenerations = nil
			if mode == "legacy unrelated change" {
				h := c.Decisions[id]
				h[len(h)-1].Scope.Statement = "Different current scope"
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		checkpointHash = decisions.Snapshot(checkpoint)
	}
	if mode == "legacy active claim" {
		managed, err := tasks.NewRepository(loc, store.Repository, checkout)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := managed.Read()
		if err != nil {
			t.Fatal(err)
		}
		key := tasks.Key(managed.Subject, initialID, config.RepoDecisions, value.Map{})
		entry := value.Obj(value.Obj(manifest["entries"])[key])
		components := value.Obj(entry["components"])
		start := worker.Start
		start.Fresh, start.Retry = true, true
		started, err := managed.Start(ctx, tasks.Capture{
			Key: key, Components: components, Fingerprint: value.MustDigest(components), Subject: managed.Subject,
			Cacheable: true, Provenance: value.Map{},
		}, start)
		if err != nil || started["action"] != "invoke" {
			t.Fatal("could not retain an original verification claim", err, started)
		}
		claim := value.Obj(started["claim"])
		if _, err := controller.Bootstrap(ctx, "HEAD"); err == nil || !strings.Contains(err.Error(), "legacy verification claim still active") {
			t.Fatal("legacy migration bypassed the original active claim", err)
		}
		manifest, err = managed.Read()
		if err != nil || !value.Equal(value.Obj(value.Obj(manifest["entries"])[key])["claim"], claim) ||
			calls["verify"] != 1 || calls["verify-successor"] != 0 {
			t.Fatal("original claim or native calls changed", err, calls)
		}
		return
	}
	if mode == "legacy unrelated change" {
		if _, err := controller.Bootstrap(ctx, "HEAD"); err == nil || !strings.Contains(err.Error(), "changed review inputs require a new cycle") {
			t.Fatal("an unrelated decision change received a successor identity", err)
		}
		state, err := store.Read("")
		if err != nil || state.Coverage.AssessmentGenerations[id] != "" || calls["verify-successor"] != 0 {
			t.Fatal("unproven transition was retained or dispatched", err, calls)
		}
		return
	}

	interrupt = true
	if _, err := controller.Bootstrap(ctx, "HEAD"); err == nil || !strings.Contains(err.Error(), "task inputs changed") {
		t.Fatal("expected the successor claim to remain active on changed capture", err)
	}
	if err := os.WriteFile(runtimeResource, []byte(originalRuntime), 0600); err != nil {
		t.Fatal(err)
	}
	managed, err := tasks.NewRepository(loc, store.Repository, checkout)
	if err != nil {
		t.Fatal(err)
	}
	input["assessment_generation"] = generation
	successorID := investigationID("verify", input)
	key := tasks.Key(managed.Subject, successorID, config.RepoDecisions, value.Map{})
	manifest, err := managed.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	claimID := value.String(value.Obj(entry["claim"])["id"])
	if claimID == "" || initialID == successorID {
		t.Fatal("successor did not keep an independent active claim", initialID, successorID, claimID)
	}
	if _, err := controller.Bootstrap(ctx, "HEAD"); err == nil || !strings.Contains(err.Error(), "explicit recovery") ||
		calls["verify-successor"] != 1 {
		t.Fatal("active successor claim was bypassed", err, calls)
	}
	resumed := worker.copy()
	resumed.Start.Recover = claimID
	controller.Worker = &resumed
	final, err := controller.Bootstrap(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	latest := final.Decisions[id][len(final.Decisions[id])-1]
	assessment := final.Assessments[latest.Verification]
	wantStatus := "confirmed"
	if provisional {
		wantStatus = "provisional"
		if !assessment.Supported || assessment.AuthoritySource != "" || assessment.AuthorityQuote != "" {
			t.Fatal("code-only verification changed authority or support", assessment)
		}
	}
	if !final.Coverage.Complete || final.Coverage.Candidates[id] != "accepted" || latest.Status != wantStatus ||
		final.Coverage.AssessmentGenerations[id] != generation ||
		assessment.Subject != decisions.AssessmentSubject(latest) ||
		assessment.Execution == final.Assessments[prior.Verification].Execution {
		t.Fatal("second assessment did not independently cover exactly the updated proof", latest, final.Coverage)
	}
	if calls["verify"] != 1 || calls["verify-successor"] != 2 ||
		calls["reconcile"] != 1 || calls["reconcile-successor"] != 1 {
		t.Fatal("unexpected replay or missing successor work", calls)
	}
	receipt, err := os.ReadFile(originalPath)
	if err != nil || !bytes.Equal(receipt, originalReceipt) {
		t.Fatal("original verification receipt changed", err)
	}
	history, err := store.Read(checkpointHash)
	if err != nil || history.Coverage.AssessmentGenerations[id] != checkpoint.Coverage.AssessmentGenerations[id] ||
		history.Coverage.Candidates[id] != "verify" {
		t.Fatal("original transition checkpoint changed", err)
	}
	manifest, err = managed.Read()
	if err != nil {
		t.Fatal(err)
	}
	run := value.Obj(value.Obj(manifest["runs"])["run"])
	reviewTasks := value.Obj(value.Obj(run["review_tasks"])["cycle"])
	if !value.Equal(run["cycles"], []string{"cycle"}) || len(reviewTasks) != 5 || len(value.Obj(run["retries"])) != 0 {
		t.Fatal("successor changed outer cycle or retry allowances", run)
	}
}
