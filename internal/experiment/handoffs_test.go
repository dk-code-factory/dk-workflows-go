package experiment

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func handoffFixture() []workflow.Outcome {
	finding := value.Map{"id": "race", "title": "Race", "path": "source.py", "line": 4, "severity": "high", "reason": "publication races cleanup", "scenario": "two overlapping callbacks", "disposition": "confirmed"}
	return []workflow.Outcome{
		{ID: "experiment/0", Complete: true, Report: value.Map{"complete": true, "findings": []any{value.Clone(finding)}, "summary": "candidate", "evidence": []any{"source.py:4"}}},
		{ID: "experiment/1", Complete: true, Report: value.Map{"complete": true, "findings": []any{value.Clone(finding)}, "verifications": []any{value.Map{"id": "race", "disposition": "confirmed", "reason": "independent trace"}}, "evidence": []any{"source.py:3-8"}, "custom_verifier_field": "must survive"}},
		{ID: "experiment/2", Complete: true, Report: value.Map{"complete": true, "findings": []any{}, "addressed_ids": []any{"race"}, "edited_paths": []any{"source.py"}, "test_limitations": "static only"}},
	}
}

func TestBoundedHandoffsPreserveCompleteRequiredReports(t *testing.T) {
	t.Parallel()
	prior := handoffFixture()
	before := value.MustDigest(prior)
	for _, test := range []struct {
		stage string
		prior int
		want  []workflow.Outcome
	}{{"experiment/1", 1, prior[:1]}, {"experiment/2", 2, prior[1:2]}, {"experiment/3", 3, prior[1:]}, {"custom/2", 2, prior[:2]}} {
		got, err := boundedDependencies(workflow.Request{ID: test.stage}, prior[:test.prior])
		if err != nil || !value.Equal(got, test.want) {
			t.Fatalf("%s: got %#v, error %v", test.stage, got, err)
		}
	}
	if before != value.MustDigest(prior) {
		t.Fatal("mutated durable reports")
	}
}

func TestIncompleteOrUnknownCandidateContractsKeepFullHistory(t *testing.T) {
	t.Parallel()
	for _, mutation := range []func([]workflow.Outcome){
		func(p []workflow.Outcome) { p[0].Report["custom_review_field"] = "do not discard" },
		func(p []workflow.Outcome) {
			value.Obj(value.List(p[0].Report["findings"])[0])["fix_constraints"] = value.Map{"preserve": []any{"backwards compatibility"}}
		},
		func(p []workflow.Outcome) {
			value.Obj(value.List(p[0].Report["findings"])[0])["proposed_patch"] = "must not disappear"
		},
		func(p []workflow.Outcome) {
			value.Obj(value.List(p[0].Report["findings"])[0])["source_urls"] = []any{"https://example.invalid/source"}
		},
		func(p []workflow.Outcome) {
			value.Obj(value.List(p[0].Report["findings"])[0])["reason"] = value.Map{"additional_constraint": "unknown nested structure"}
		},
		func(p []workflow.Outcome) { delete(p[0].Report, "findings") },
		func(p []workflow.Outcome) { p[0].Error = "partial" },
		func(p []workflow.Outcome) { p[1].Complete = false },
		func(p []workflow.Outcome) { delete(p[1].Report, "verifications") },
		func(p []workflow.Outcome) { p[1].Report["verifications"] = nil },
		func(p []workflow.Outcome) { p[1].Report["verifications"] = value.Map{} },
		func(p []workflow.Outcome) {
			p[1].Report["verifications"] = append(value.List(p[1].Report["verifications"]), value.Map{"id": "phantom", "disposition": "confirmed"})
		},
		func(p []workflow.Outcome) { p[0].Report["findings"] = []any{} },
		func(p []workflow.Outcome) {
			p[1].Report["verifications"] = []any{value.Map{"id": "other", "disposition": "confirmed"}}
		},
		func(p []workflow.Outcome) {
			value.Obj(value.List(p[1].Report["verifications"])[0])["disposition"] = "rejected"
		},
		func(p []workflow.Outcome) { value.Obj(value.List(p[1].Report["findings"])[0])["scenario"] = "" },
		func(p []workflow.Outcome) { p[1].Report["findings"] = []any{} },
		func(p []workflow.Outcome) { p[2].ID = "different-stage" },
	} {
		prior := handoffFixture()
		mutation(prior)
		got, err := boundedDependencies(workflow.Request{ID: "experiment/3"}, prior)
		if err != nil || !value.Equal(got, prior) {
			t.Fatalf("lost candidate context: %#v, error %v", got, err)
		}
	}
}

func TestRejectedAndUnverifiedCandidateDispositionsSurvive(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"rejected", "unverified"} {
		prior := handoffFixture()
		prior[1].Report["findings"] = []any{}
		value.Obj(value.List(prior[1].Report["verifications"])[0])["disposition"] = disposition
		got, err := boundedDependencies(workflow.Request{ID: "experiment/2"}, prior[:2])
		if err != nil || len(got) != 1 || !value.Equal(got[0].Report, prior[1].Report) {
			t.Fatalf("lost %s disposition: %#v, %v", disposition, got, err)
		}
	}
}

type handoffBackend struct {
	base         fakeBackend
	dependencies map[string]int
	prompts      map[string]string
	instructions map[string]string
}

func (b *handoffBackend) Run(ctx context.Context, r agents.Request, emit func(agents.Event)) (agents.Response, error) {
	var payload value.Map
	if err := json.Unmarshal([]byte(r.Prompt), &payload); err != nil {
		return agents.Response{}, err
	}
	if id := value.String(payload["assignment"]); id != "coordinator" {
		b.dependencies[id] = len(value.List(value.Obj(payload["inputs"])["previous"]))
		if b.prompts != nil {
			b.prompts[id] = r.Prompt
			b.instructions[id] = r.Agent.Instructions
		}
	}
	return b.base.Run(ctx, r, emit)
}

func TestHandoffLeavesReviewersAndIncomingPayloadsUnchanged(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		for _, mode := range []string{"go", "agent"} {
			t.Run("own="+strconv.FormatBool(own)+"/"+mode, func(t *testing.T) {
				t.Parallel()
				root := fixture(t, own)
				backends := []*handoffBackend{}
				for _, handoffs := range []bool{false, true} {
					backend := &handoffBackend{base: fakeBackend{wantWrite: own}, dependencies: map[string]int{}, prompts: map[string]string{}, instructions: map[string]string{}}
					run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: mode, Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Handoffs: handoffs})
					if err != nil || !run.Complete {
						t.Fatalf("%s own=%v handoffs=%v: %v", mode, own, handoffs, err)
					}
					backends = append(backends, backend)
				}
				for stage, prompt := range backends[0].prompts {
					if stage == "experiment/0" || stage == "experiment/1" {
						if normalizedReceiptIDs(t, prompt) != normalizedReceiptIDs(t, backends[1].prompts[stage]) {
							t.Fatalf("%s own=%v changed %s reviewer payload", mode, own, stage)
						}
					}
					if backends[0].instructions[stage] != backends[1].instructions[stage] {
						t.Fatalf("changed %s semantic instructions", stage)
					}
				}
			})
		}
	}
}

func normalizedReceiptIDs(t *testing.T, prompt string) string {
	t.Helper()
	payload, err := value.Object([]byte(prompt))
	if err != nil {
		t.Fatal(err)
	}
	for _, prior := range value.List(value.Obj(payload["inputs"])["previous"]) {
		value.Obj(prior)["evidence"] = "<native-receipt-id>"
	}
	data, err := value.Canonical(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBothSchedulersUseSameOptInDependencies(t *testing.T) {
	t.Parallel()
	root := fixture(t, true)
	for _, mode := range []string{"go", "agent"} {
		backend := &handoffBackend{base: fakeBackend{wantWrite: true}, dependencies: map[string]int{}}
		run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: mode, Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Handoffs: true})
		if err != nil || !run.Complete || len(run.Stages) != 4 || len(run.HandoffAudit) != 4 {
			t.Fatalf("%s: %#v, %v", mode, run, err)
		}
		for stage, count := range []int{0, 1, 1, 2} {
			if got := backend.dependencies["experiment/"+strconv.Itoa(stage)]; got != count {
				t.Fatalf("%s stage %d: dependencies=%d, want %d", mode, stage, got, count)
			}
		}
		if run.Patch != "" || run.RemoteMutations != 0 {
			t.Fatal("unexpected effects")
		}
	}
}

// This opt-in measurement reuses immutable, already captured native reports. It
// measures payload bytes only; fresh model receipts are required for token claims.
func TestMeasureCapturedHandoffs(t *testing.T) {
	t.Parallel()
	root := os.Getenv("HANDOFF_CAPTURE_ROOT")
	if root == "" {
		t.Skip("set HANDOFF_CAPTURE_ROOT to measure retained native reports")
	}
	paths, err := filepath.Glob(filepath.Join(root, "runs", "*", "stages.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows := []any{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var stages []workflow.Outcome
		if err := json.Unmarshal(data, &stages); err != nil {
			t.Fatal(err)
		}
		before, after, elided := 0, 0, 0
		for n, stage := range stages {
			selected, err := boundedDependencies(workflow.Request{ID: stage.ID}, stages[:n])
			if err != nil {
				t.Fatal(err)
			}
			oldBytes, _ := value.Canonical(handoffValues(stages[:n]))
			newBytes, _ := value.Canonical(handoffValues(selected))
			before += len(oldBytes)
			after += len(newBytes)
			elided += len(stages[:n]) - len(selected)
		}
		rows = append(rows, value.Map{"cell": filepath.Base(filepath.Dir(path)), "before_bytes": before, "after_bytes": after, "elided_reports": elided})
	}
	encoded, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if output := os.Getenv("HANDOFF_MEASURE_OUTPUT"); output != "" {
		if err := os.WriteFile(output, append(encoded, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(string(encoded))
}
