package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestPublishedDevelopmentReviewerUsesApprovedStageAndReadOnlyValidation(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Claude, agents.Codex} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			x := smallFixFixture(t, "ci")
			x.ci = func(head string) ([]any, []any, []any) {
				checks, runs, jobs := fixtureRound(head, 1, false)
				for _, row := range []any{checks[0], runs[0], jobs[0]} {
					value.Obj(row)["conclusion"] = "success"
				}
				return checks, runs, jobs
			}
			draft := enableDraftFixture(x)
			f := x.f
			const staged = "Publish the initial answer with the old label. Repair the label only after the original draft CI fails."
			f.body += "\n\n- [ ] " + staged
			f.designA = staged
			if provider == agents.Claude {
				f.nativeModel = "claude-sonnet-fixture"
			}
			var reviewID string
			const commentary = "Inspected the exact published source and its registered test scope."
			f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
				observed := value.Obj(f.observed[id]["inputs"])
				if strings.HasPrefix(id, f.id+"/pr-iteration/own_pr/") && strings.Count(id, "/") == 3 {
					reviewID = id
					approved := value.Obj(observed[publishedDevelopmentReviewInput])
					wantHead, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+f.id, "commit")
					if err != nil {
						return agents.Response{}, err
					}
					required := value.Obj(approved["requirements"])
					criteria := value.List(required["criteria"])
					design := value.Obj(approved["selected_design"])
					if approved["head"] != wantHead || observed["head"] != wantHead {
						return agents.Response{}, fmt.Errorf("scoped reviewer head %v and captured head %v differ from current head %s", approved["head"], observed["head"], wantHead)
					}
					if !strings.Contains(value.String(required["text"]), staged) || len(criteria) == 0 ||
						value.Obj(criteria[len(criteria)-1])["text"] != staged || design["approach"] != staged || len(design) != 10 {
						return agents.Response{}, errors.New("native reviewer lost the approved stage, criterion or exact design")
					}
					if (native.Agent.OutputSchema != nil) != (provider == agents.Claude) ||
						!strings.Contains(native.Agent.Instructions, "no validation execution or refresh capability") ||
						!strings.Contains(native.Agent.Instructions, "never substitutes for required selected tests, current-head CI or readiness") {
						return agents.Response{}, errors.New("native reviewer received the wrong format or validation duty")
					}
					found := map[string]bool{}
					for _, tool := range native.Agent.Tools {
						found[tool.Name] = true
					}
					if found["run_validation"] || found["refresh_validation"] || found["write_file"] || !found["read_file"] ||
						!found["validation_policy"] || !found["validation_receipt"] {
						return agents.Response{}, errors.New("published reviewer broker surface differs from its read-only assignment")
					}
					report, err := value.Object(raw)
					if err != nil {
						return agents.Response{}, err
					}
					report["summary"] = "Reviewed original staged scope."
					if provider == agents.Claude {
						raw, err = value.Canonical(report)
						return agents.Response{Text: commentary, Structured: raw}, err
					}
					raw, err = value.Canonical(report)
					return agents.Response{Text: string(raw)}, err
				}
				if observed[publishedDevelopmentReviewInput] != nil {
					return agents.Response{}, errors.New("published review evidence escaped into a different assignment")
				}
				if native.Agent.OutputSchema != nil {
					report, err := value.Object(raw)
					if err != nil {
						return agents.Response{}, err
					}
					if strings.HasPrefix(id, "repo-decisions/maintenance/") {
						delete(report, "boundaries")
						delete(report, "checklist")
					}
					if !value.Text(report["summary"]) {
						report["summary"] = "Inspected the assigned fixture evidence."
					}
					raw, err = value.Canonical(report)
					return agents.Response{Text: string(raw), Structured: raw}, err
				}
				return agents.Response{Text: string(raw)}, nil
			}
			state, err := f.run(nil)
			if err != nil || draft.ready != 1 || x.creates != 1 || reviewID == "" || f.calls[reviewID] != 1 {
				t.Fatalf("expected one reviewed draft and normal readiness: %s, %v, %v", reviewID, state["error"], err)
			}
			store := f.last.Effects
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			var retained Outcome
			for _, raw := range value.Obj(manifest["entries"]) {
				entry := value.Obj(raw)
				if value.Obj(value.Obj(entry["components"])["task"])["id"] == reviewID {
					result, err := store.Saved(entry)
					if err != nil {
						t.Fatal(err)
					}
					retained, err = restoredTerminal(result, reviewID)
					if err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			receipt, err := tasks.ValidateNativeReceipt(ctx, f.loc, reviewID, retained.NativeEvidence)
			if err != nil {
				t.Fatal(err)
			}
			if provider == agents.Claude && (retained.NativeEvidence["output_contract"] != tasks.StructuredPublishedDevelopmentReviewVersion ||
				receipt["text"] != commentary || !value.Equal(receipt["structured"], retained.Report)) {
				t.Fatal("structured reviewer evidence did not preserve both native channels")
			}
			if provider == agents.Codex && (retained.NativeEvidence["output_contract"] != nil || receipt["structured"] != nil) {
				t.Fatal("raw reviewer was bound to the Claude result contract")
			}
		})
	}
}

func TestPublishedReviewRequiresVerifiedHeadAndOriginalProof(t *testing.T) {
	t.Parallel()
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	proof := value.Map{"request": id}
	scope := publishedReview{id: id, proof: value.MustDigest(proof), evidence: value.Map{"requirements": "approved"}}
	ctx := context.WithValue(context.Background(), publishedReviewKey{}, scope)
	request := Request{ID: id + "/pr-iteration/own_pr/0", Role: "reviewer",
		Inputs:      value.Map{"head": "user-head", publishedDevelopmentReviewInput: value.Map{"head": "user-head"}},
		development: &developmentAuthority{ID: id}, lifecycle: &github.LifecyclePin{Pull: github.Pull{Head: "current-head"}}}
	prepared, err := bindPublishedDevelopmentReview(ctx, request)
	if err != nil || publishedDevelopmentReviewer(prepared) {
		t.Fatal("unverified head or user-supplied marker authorized a scoped review", err)
	}
	request = request.withControllerEvidence("head", "current-head").withControllerEvidence("development_alternatives", value.Map{"proof": proof})
	prepared, err = bindPublishedDevelopmentReview(ctx, request)
	if err != nil || !publishedDevelopmentReviewer(prepared) || value.Obj(prepared.Inputs[publishedDevelopmentReviewInput])["head"] != "current-head" {
		t.Fatal("exact current head and retained proof did not establish reviewer scope", err)
	}
	request = request.withControllerEvidence("head", "different-head")
	if _, err = bindPublishedDevelopmentReview(ctx, request); err == nil {
		t.Fatal("a changed head was accepted as the retained reviewed head")
	}
}

func TestPublishedDevelopmentReviewNativeCapAndActionableFinding(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"actionable-finding", "both-caps-raw", "both-caps-structured", "missing-structured"} {
		t.Run(outcome, func(t *testing.T) {
			f := newNativeContinuationFixture(t)
			request := Request{ID: f.id + "/pr-iteration/own_pr/0", Role: "reviewer",
				Checklist: tasks.CompletionChecklist(), nativeOutputSchema: publishedDevelopmentReviewOutputSchema()}
			request = request.withControllerEvidence(publishedDevelopmentReviewInput, value.Map{"head": "owned-test-head"})
			finding := value.Map{"description": "Unrelated parser bytes changed.", "path": "parser.go", "line": 4,
				"details": []string{"Unexpected newline."}, "evidence": []string{"parser.go:4"}}
			report := completionFixtureReport(value.Map{"complete": true, "summary": "Found unexpected source change.",
				"findings": []any{finding}, "evidence": []any{"parser.go:4"}})
			native := agents.Response{Text: "Original SDK commentary."}
			if outcome == "both-caps-raw" {
				native.Text = strings.Repeat("x", 8193)
			}
			if outcome == "both-caps-structured" {
				report["summary"] = strings.Repeat("x", 8193)
			}
			if outcome != "missing-structured" {
				native.Structured, _ = value.Canonical(report)
			}
			sdk := SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: f.directory, Config: f.loader,
				Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) { return native, nil })}
			out, err := sdk.Execute(context.Background(), request)
			switch outcome {
			case "actionable-finding":
				findings := fixFindings(out)
				if err != nil || !out.Complete || len(findings) != 1 || !value.Equal(value.Obj(findings[0])["finding"], finding) {
					t.Fatal("native transport lost the actionable finding before normal verification", err)
				}
			case "missing-structured":
				if err == nil || !strings.Contains(err.Error(), "structured output") || out.Complete {
					t.Fatal("missing native structured result was accepted", err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), "output exceeds reserved 8 KB") || out.Complete {
					t.Fatalf("%s escaped the original cap: %v", outcome, err)
				}
			}
		})
	}
}
