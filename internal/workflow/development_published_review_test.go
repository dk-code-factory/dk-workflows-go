package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestPublishedDevelopmentReviewerUsesApprovedStageAndReadOnlyValidation(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name     string
		provider agents.Provider
		concern  bool
	}{
		{name: "claude", provider: agents.Claude},
		{name: "codex", provider: agents.Codex},
		{name: "claude-current-concern", provider: agents.Claude, concern: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			provider := fixture.provider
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
						approved["guidance"] != publishedReviewCurrentBlockersVersion ||
						!strings.Contains(native.Agent.Instructions, "no validation execution or refresh capability") ||
						!strings.Contains(native.Agent.Instructions, "never substitutes for required selected tests, current-head CI or readiness") ||
						!strings.Contains(native.Agent.Instructions, "Return empty concerns and blockers arrays when no current barrier remains") ||
						!strings.Contains(native.Agent.Instructions, "later test, CI and readiness checkpoints in evidence") {
						return agents.Response{}, errors.New("native reviewer received the wrong format or validation duty")
					}
					if provider == agents.Claude {
						properties := value.Obj(value.Obj(native.Agent.OutputSchema)["properties"])
						for _, field := range []string{"blockers", "concerns"} {
							if !strings.Contains(value.String(value.Obj(properties[field])["description"]), "assigned published head") {
								return agents.Response{}, fmt.Errorf("native structured %s lacks current review scope", field)
							}
						}
					}
					found := map[string]bool{}
					for _, tool := range native.Agent.Tools {
						found[tool.Name] = true
					}
					if found["run_validation"] || found["refresh_validation"] || found["write_file"] || !found["read_file"] || !found["list_files"] ||
						!found["validation_policy"] || !found["validation_receipt"] {
						return agents.Response{}, errors.New("published reviewer broker surface differs from its read-only assignment")
					}
					list := validationTool(t, native.Agent.Tools, "list_files")
					files, err := list.Execute(ctx, json.RawMessage(`{}`))
					if err != nil || value.Obj(files)["head"] != wantHead {
						return agents.Response{}, fmt.Errorf("native reviewer did not receive its pinned Git tree: %v", err)
					}
					report, err := value.Object(raw)
					if err != nil {
						return agents.Response{}, err
					}
					report["summary"] = "Reviewed original staged scope."
					report["evidence"] = []any{"The current staged change follows the approved plan; the next CI checkpoint is pending."}
					report["concerns"], report["blockers"] = []any{}, []any{}
					if fixture.concern {
						// Even a report marked complete cannot clear a concern.
						report["concerns"] = []any{"Cannot verify the changed source against a current governing requirement."}
					}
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
			if fixture.concern {
				if err != nil || state["state"] != "blocked" || draft.ready != 0 || x.creates != 1 ||
					reviewID == "" || f.calls[reviewID] != 1 || !strings.Contains(value.String(state["error"]), "unresolved concerns prevent fix cycle completion") {
					t.Fatalf("a genuine published review concern did not block readiness: %s, %v, %v", reviewID, state["error"], err)
				}
			} else if err != nil || draft.ready != 1 || x.creates != 1 || reviewID == "" || f.calls[reviewID] != 1 {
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

func TestPublishedReviewCaptureAndToolsKeepCommittedSourceAfterLocalRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	git := func(args ...string) []byte {
		t.Helper()
		raw, err := tasks.Git(ctx, f.directory, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return raw
	}
	write := func(name, content string) {
		t.Helper()
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	const published = "func answer() int { return 2 }\nfunc answerLabel() string { return \"one\" }\n"
	const repaired = "func answer() int { return 2 }\nfunc answerLabel() string { return \"two\" }\n"
	write("src/answer.go", published)
	write("src/deleted.go", "published and locally deleted\n")
	write("other.txt", "outside scope")
	if err := os.Symlink("answer.go", filepath.Join(f.directory, "src/link")); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "published fixture")
	base := strings.TrimSpace(string(git("rev-parse", "HEAD")))
	git("update-index", "--add", "--cacheinfo", "160000,"+base+",src/submodule")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "published gitlink")
	head := strings.TrimSpace(string(git("rev-parse", "HEAD")))
	const pr = "https://github.com/o/r/pull/1"
	store, err := tasks.New(f.loc, "github.com/o/r", pr, f.directory)
	if err != nil {
		t.Fatal(err)
	}
	sdk := f.worker()
	definition := LeafDefinition{Store: store, Directory: f.directory, Config: f.loader, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return sdk.ExecutionIdentity(r, "published-fixture-runtime"), nil
	}}
	paths := []string{"src"}
	req := Request{ID: f.id + "/pr-iteration/own_pr/0", Role: "reviewer", Binding: &StageBinding{Paths: &paths}}
	req = req.withControllerEvidence(publishedDevelopmentReviewInput, value.Map{"head": head, "source_version": publishedReviewSourceVersion})
	runtime := filepath.Join(f.runtime, ".universal-runtime")
	managed := ManagedWorker{Store: store, Spec: func(ctx context.Context, req Request) (value.Map, error) {
		return definition.spec(ctx, req, runtime)
	}}
	capture := func() (Request, tasks.Capture) {
		t.Helper()
		prepared, captured, _, err := managed.prepare(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return prepared, captured
	}
	_, first := capture()
	firstContinuation, err := sdk.continuationCapture(ctx, req, "published-fixture-runtime", runtime)
	if err != nil {
		t.Fatal(err)
	}
	write("src/answer.go", repaired)
	write("src/staged.go", "a later local addition")
	write("src/untracked.go", "an untracked local file")
	git("add", "src/answer.go", "src/staged.go")
	if err := os.Remove(filepath.Join(f.directory, "src/deleted.go")); err != nil {
		t.Fatal(err)
	}
	prepared, second := capture()
	if first.Fingerprint != second.Fingerprint || !value.Equal(first.Components, second.Components) {
		t.Fatal("A local repair changed the published review source capture")
	}
	secondContinuation, err := sdk.continuationCapture(ctx, req, "published-fixture-runtime", runtime)
	if err != nil || firstContinuation.Fingerprint != secondContinuation.Fingerprint {
		t.Fatalf("A local repair changed the pinned review continuation: %v", err)
	}
	saved, err := store.CapturedAssignment(second)
	if err != nil {
		t.Fatal(err)
	}
	resources := value.Obj(saved["source_files"])
	if len(resources) != 2 || value.Obj(resources["src/answer.go"])["kind"] != "git_blob" || resources["src/deleted.go"] == nil {
		t.Fatalf("Wrong retained Git source set: %v", resources)
	}
	if len(prepared.sourceFiles) != 2 || !prepared.sourceFiles["src/answer.go"] || !prepared.sourceFiles["src/deleted.go"] {
		t.Fatalf("Wrong admitted Git source set: %v", prepared.sourceFiles)
	}
	tools, err := ScopedRepositoryTools(filepath.Join(f.directory, "src"), false, prepared)
	if err != nil {
		t.Fatal(err)
	}
	read := validationTool(t, tools, "read_file")
	result, err := read.Execute(ctx, json.RawMessage(`{"path":"src/answer.go","offset":1,"limit":1}`))
	want := value.Map{"head": head, "path": "src/answer.go", "offset": 1, "mode": 0644, "sha256": value.Hash([]byte(published)),
		"total_lines": 3, "lines": []string{`func answerLabel() string { return "one" }`}}
	if err != nil || !value.Equal(result, want) {
		t.Fatalf("Review returned bytes outside its exact published blob: %v, %v", result, err)
	}
	result, err = validationTool(t, tools, "list_files").Execute(ctx, json.RawMessage(`{"path":"src"}`))
	if err != nil || !value.Equal(result, value.Map{"head": head, "files": []string{"src/answer.go", "src/deleted.go"}, "truncated": false}) {
		t.Fatalf("Review exposed files outside the published scope: %v, %v", result, err)
	}
	result, err = read.Execute(ctx, json.RawMessage(`{"path":"src/deleted.go"}`))
	if err != nil || value.Obj(result)["sha256"] != value.Hash([]byte("published and locally deleted\n")) {
		t.Fatalf("A deleted worktree file changed access to its published blob: %v, %v", result, err)
	}
	for _, name := range []string{"src/link", "src/submodule", "src/staged.go", "src/untracked.go", "other.txt", "../src/answer.go", ".git/config"} {
		if _, err := read.Execute(ctx, json.RawMessage(fmt.Sprintf(`{"path":%q}`, name))); err == nil {
			t.Errorf("review unexpectedly read %s", name)
		}
	}
	ordinary, err := ScopedRepositoryTools(f.directory, false, Request{Role: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	result, err = validationTool(t, ordinary, "read_file").Execute(ctx, json.RawMessage(`{"path":"src/answer.go"}`))
	if err != nil || value.Obj(result)["sha256"] != value.Hash([]byte(repaired)) || value.Obj(result)["head"] != nil {
		t.Fatalf("Ordinary reviewers lost their worktree source scope: %v, %v", result, err)
	}
	if before := git("diff", "--cached", "--name-only"); !strings.Contains(string(before), "src/staged.go") {
		t.Fatal("Published review consumed or changed the staged repair")
	}
	if current, err := os.ReadFile(filepath.Join(f.directory, "src/answer.go")); err != nil || string(current) != repaired {
		t.Fatalf("Published review changed the local repair: %v", err)
	}
	missing := req.withControllerEvidence(publishedDevelopmentReviewInput, value.Map{"head": strings.Repeat("a", 40)})
	if _, err := capturePublishedReviewSources(ctx, f.directory, missing); err == nil {
		t.Fatal("Unavailable published head fell back to working source")
	}
	missing.Binding = &StageBinding{Paths: &[]string{}}
	if sources, err := capturePublishedReviewSources(ctx, f.directory, missing); err != nil || len(sources) != 0 {
		t.Fatalf("Explicit empty scope attempted to load a tree: %v, %v", sources, err)
	}

	// Recreate the previous runtime's persisted worktree capture without
	// rewriting a current snapshot or using the new source view as old proof.
	legacy := value.Clone(saved).(value.Map)
	delete(value.Obj(value.Obj(value.Obj(legacy["request"])["inputs"])[publishedDevelopmentReviewInput]), "source_version")
	tree, routes, _, ignored, err := definition.captureLeafWorktreeSources(ctx, req, nil, true)
	if err != nil || ignored || value.Obj(tree["src/answer.go"])["sha256"] != value.Hash([]byte(repaired)) {
		t.Fatalf("Legacy capture did not contain the worktree repair: %v, %v", tree, err)
	}
	legacy["source_files"], legacy["source_routes"] = tree, routes
	raw, err := value.Canonical(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacySnapshot := filepath.Join(store.Root, "inputs", value.Hash(raw)+".json")
	if err := storage.Atomic(legacySnapshot, raw); err != nil {
		t.Fatal(err)
	}
	legacySpec, err := managed.Spec(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(legacySpec["inputs"])["assignment"] = legacySnapshot
	originalSpec := managed.Spec
	managed.Spec = func(context.Context, Request) (value.Map, error) { return legacySpec, nil }
	calls := 0
	managed.Start = tasks.StartOptions{Run: f.id, Cycle: f.id}
	managed.Worker = managedFixtureWorker(t, store, workerFunc(func(_ context.Context, request Request) (Outcome, error) {
		calls++
		report := completionFixtureReport(value.Map{"complete": true, "summary": "Reviewed assigned evidence.",
			"findings": []any{}, "evidence": []any{"src/answer.go"}})
		body, err := value.Canonical(report)
		return Outcome{ID: request.ID, Complete: true, Evidence: request.ID, Original: body, Report: report,
			NativeReceipt: value.Map{"taskId": request.ID, "cost": value.Map{"status": "completed"}}}, err
	}))
	old, err := managed.Execute(ctx, req)
	if err != nil || !old.Complete || calls != 1 {
		t.Fatalf("Could not retain original accepted evidence: %v, %v", old.Report, err)
	}
	managed.Spec = originalSpec
	if out, err := managed.Execute(ctx, req); err == nil || out.Reused || calls != 1 {
		t.Fatalf("Legacy worktree review reused without refresh: %v, %v", out.Report, err)
	}
	refreshed, err := managed.Execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), req)
	if err != nil || !refreshed.Complete || refreshed.Reused || refreshed.Evidence == old.Evidence || calls != 2 {
		t.Fatalf("Ordinary explicit refresh did not accept pinned-source review: %v, %v", refreshed.Report, err)
	}
	if retained, err := os.ReadFile(legacySnapshot); err != nil || string(retained) != string(raw) {
		t.Fatalf("Refresh overwrote the legacy captured assignment: %v", err)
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
	if publishedReviewCurrentBlockers(prepared) || strings.Contains(publishedDevelopmentReviewGuide(prepared), "Return empty concerns") {
		t.Fatal("legacy captured review unexpectedly received new guidance")
	}
	oldProperties := value.Obj(publishedDevelopmentReviewOutputSchema(prepared)["properties"])
	if value.Obj(oldProperties["concerns"])["description"] != nil || value.Obj(oldProperties["blockers"])["description"] != nil {
		t.Fatal("legacy captured review's output schema changed")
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
			request := Request{ID: f.id + "/pr-iteration/own_pr/0", Role: "reviewer", Checklist: tasks.CompletionChecklist()}
			request = request.withControllerEvidence(publishedDevelopmentReviewInput, value.Map{"head": "owned-test-head"})
			request.nativeOutputSchema = publishedDevelopmentReviewOutputSchema(request)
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
