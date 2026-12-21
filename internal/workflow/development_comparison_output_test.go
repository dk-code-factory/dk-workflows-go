package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestStructuredDevelopmentComparisonKeepsNativeAndGoAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failure string
	}{
		{"compact-complete", ""},
		{"missing-structured-result", "invalid structured output"},
		{"unexpected-rating-criterion", "invalid structured output"},
		{"invalid-score", "evidence-backed integer ratings 0..100 required"},
		{"oversized-text", "output exceeds reserved 8 KB"},
		{"oversized-structured-result", "output exceeds reserved 8 KB"},
		{"completion-only", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newNativeContinuationFixture(t)
			if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
				t.Fatal(err)
			}
			store, err := tasks.NewRepository(f.loc, "github.com/o/r", f.directory)
			if err != nil {
				t.Fatal(err)
			}
			const target = "original-requirements"
			assessment := issueAssessment()
			assessment["evidence"] = []any{"issue:7"}
			request := Request{
				ID: f.id + "/issue-alternatives/comparison-0", Role: "reviewer", BehaviorRole: "comparison",
				originalComparison: true, Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
				Inputs:           value.Map{"rubric": "whole", "target_revision": target},
				decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}},
				Validate: func(report value.Map) error {
					_, err := alternatives.AssessedComparison(report, assessment, "whole", target, false)
					return err
				},
			}
			request = request.withControllerEvidence("assessment", assessment).
				withControllerEvidence("repository_decisions", value.Map{
					"commitments": []any{}, "proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources),
				})
			first := issueSolution("first", "smallest", 90)
			second := issueSolution("second", "alternative", 70)
			first["rating_evidence"] = value.Map{"quality": "Preserves delimiter bytes (parser_test.go:18)."}
			second["rating_evidence"] = value.Map{"quality": "Trims trailing delimiters (parser.go:41)."}
			second["feasible"] = false
			second["feasibility_reason"] = "Trims bytes that issue:7 requires preserving."
			second["material_doubts"] = []any{"Legacy parser delimiter behavior is unverified (parser_test.go:18)."}
			report := completionFixtureReport(value.Map{
				"complete": true, "summary": "Compared delimiter handling.", "findings": []any{"Current tests omit legacy inputs."},
				"rubric": "whole", "target_revision": target, "alternative_coverage": "Two plausible designs.",
				"solutions": []any{first, second},
				"evidence":  []any{"issue:7"},
			})
			valid, err := value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "unexpected-rating-criterion" {
				value.Obj(value.List(report["solutions"])[0])["ratings"] = value.Map{"unassigned": 90}
			}
			if tc.name == "invalid-score" {
				value.Obj(value.List(report["solutions"])[0])["ratings"] = value.Map{"quality": 101}
			}
			if tc.name == "oversized-structured-result" {
				report["summary"] = strings.Repeat("x", 8193)
			}
			if tc.name == "completion-only" {
				delete(value.Obj(value.List(report["checklist"])[0]), "evidence")
			}
			body, err := value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			native := agents.Response{Text: "Native progress text remains intact.", Structured: body}
			if tc.name == "missing-structured-result" {
				native = agents.Response{Text: string(valid)}
			}
			if tc.name == "oversized-text" {
				native.Text = strings.Repeat("x", 8193)
			}
			sdk := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: f.directory, Config: f.loader}
			primaries, checks := 0, 0
			sdk.Backend = leafBackend(func(_ context.Context, invocation agents.Request) (agents.Response, error) {
				if invocation.Agent.OutputSchema != nil {
					primaries++
					if tc.name == "compact-complete" {
						instructions := invocation.Agent.Instructions
						for _, phrase := range []string{"hard 8 KiB", "exact option ID and field for completed checklist evidence",
							"State each supporting fact in its primary field", "distinct material evidence and counterevidence", "required verbatim design fields",
							"empty findings array when all findings are already recorded"} {
							if !strings.Contains(instructions, phrase) {
								t.Errorf("native instructions omit %q", phrase)
							}
						}
						properties := value.Obj(value.Obj(invocation.Agent.OutputSchema)["properties"])
						check := value.Obj(value.Obj(value.Obj(properties["checklist"])["items"])["properties"])
						option := value.Obj(value.Obj(value.Obj(properties["solutions"])["items"])["properties"])
						if !strings.Contains(value.String(value.Obj(check["evidence"])["description"]), "short exact source or option-field references when sufficient") ||
							!strings.Contains(value.String(value.Obj(option["rating_evidence"])["description"]), "For each criterion") ||
							!strings.Contains(value.String(value.Obj(properties["findings"])["description"]), "distinct material counterevidence") {
							t.Error("native schema omits concise checklist, ratings, or distinct-finding guidance")
						}
					}
					return native, nil
				}
				checks++
				if tc.name != "completion-only" || !strings.Contains(invocation.Agent.Instructions, "retained assignment only") {
					return agents.Response{}, errors.New("structured comparison fell back to an ordinary report")
				}
				return agents.Response{Text: string(valid)}, nil
			})
			definition := LeafDefinition{Store: store, Config: f.loader, Directory: f.directory, ReadOnly: true,
				Execution: func(r Request) (value.Map, error) { return sdk.ExecutionIdentity(r, "offline-comparison"), nil }}
			worker := ManagedWorker{Worker: sdk, Store: store, Start: tasks.StartOptions{Run: f.id, Cycle: f.id},
				Spec: func(ctx context.Context, r Request) (value.Map, error) {
					return definition.spec(ctx, r, filepath.Join(f.runtime, ".universal-runtime"))
				}}
			out, err := worker.Execute(ctx, request)
			wantComplete := tc.name == "compact-complete"
			if out.Complete != wantComplete || primaries != 1 || checks != 0 ||
				wantComplete && err != nil ||
				tc.failure != "" && (err == nil || !strings.Contains(err.Error(), tc.failure)) {
				t.Fatalf("comparison acceptance or guard changed: complete=%t primary=%d completion=%d err=%v", out.Complete, primaries, checks, err)
			}
			if out.NativeReceipt["text"] != native.Text {
				t.Fatal("comparison lost its actual native text")
			}
			if wantComplete && value.MustDigest(out.Report) != value.MustDigest(report) {
				t.Fatal("accepted comparison lost material evidence or altered its native structured report")
			}
			if tc.name == "completion-only" {
				out, err = worker.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request)
				if err != nil || !out.Complete || primaries != 1 || checks != 1 {
					t.Fatalf("completion did not reuse the original structured primary: complete=%t primary=%d completion=%d err=%v", out.Complete, primaries, checks, err)
				}
			}
		})
	}
}
