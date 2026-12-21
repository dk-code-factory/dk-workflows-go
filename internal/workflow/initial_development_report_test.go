package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestStructuredFirstDevelopmentPublishesBeforeDeferredRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x, _ := newScopedDevelopmentReportFixture(t)
	f := x.f
	const first = "package first\n\nconst answer = 2\nconst label = \"one\"\n"
	const repaired = "package first\n\nconst answer = 2\nconst label = \"two\"\n"
	const staged = "Publish the initial answer change with the old label. After the exact published CI round fails, repair the label in a second revision."
	const commitCommentary = "Reviewed the first revision. The retained SDK text may contain commentary."
	const commentary = "Implementation and local validation finished.\n```json\n{\"complete\":false}\n```"
	f.body += "\n\n" + staged
	f.designA = staged
	f.nativeModel = "claude-sonnet-fixture"
	f.implementationEffects = []fileEffect{{Kind: "add", Path: "first.go", Content: first, Mode: 0644}}
	f.iterationEffects = []fileEffect{{Kind: "modify", Path: "first.go", Content: repaired, Mode: 0644, Expected: value.Hash([]byte(first)), ExpectedMode: 0644}}
	f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"instructions": "Repair the label after the published CI failure.", "role": "implementation"},
		value.Map{"instructions": "Review the follow-up repair.", "role": "reviewer"},
	}, []any{})
	pending, interrupted := true, false
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 1, pending) }
	f.beforeDevelop = func(r *Runtime) {
		r.initialPublicationFault = func(phase string) error {
			if phase == "after-native-result" && x.creates == 1 && !interrupted {
				interrupted = true
				return errors.New("interrupted before initial draft receipt reconciliation")
			}
			return nil
		}
	}
	f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
		switch id {
		case f.id + "/issue-alternatives/comparison-0":
			report, err := value.Object(raw)
			if err != nil {
				return agents.Response{}, err
			}
			report["summary"] = "Compared the staged design and its alternative."
			raw, err = value.Canonical(report)
			return agents.Response{Text: string(raw), Structured: raw}, err
		case f.id + "/implementation":
			inputs := value.Obj(f.observed[id]["inputs"])
			checklist := value.Obj(value.Obj(native.Agent.OutputSchema["properties"])["checklist"])
			status := value.Obj(value.Obj(value.Obj(checklist["items"])["properties"])["status"])
			if native.Agent.Provider != agents.Claude || native.Agent.OutputSchema == nil ||
				!strings.Contains(native.Agent.Instructions, "leave that later work out of this checkout, even if it edits the same file") ||
				!strings.Contains(native.Agent.Instructions, "Assess checklist completion against this first assignment only.") ||
				!strings.Contains(native.Agent.Instructions, "Put explicitly deferred work and its future checkpoints in evidence or findings") ||
				!strings.Contains(native.Agent.Instructions, "Leave every missing first-stage requirement or unverified required validation item unfinished") ||
				!strings.Contains(native.Agent.Instructions, "For assigned local tests, check validation_policy after edits and use refresh_validation when an existing recipe is unavailable or needs refresh") ||
				!strings.Contains(native.Agent.Instructions, "Run only the originally registered operations and cite their exact receipt digests.") ||
				!strings.Contains(value.String(status["description"]), "Evaluate only work required for this assigned first stage.") ||
				!strings.Contains(value.String(status["description"]), "Use unfinished for missing current work or proof.") ||
				!strings.Contains(native.Prompt, staged) || value.Obj(value.Obj(inputs["selected_designs"])["whole"])["approach"] != staged {
				return agents.Response{}, errors.New("first draft lost the explicit stage, whole requirements or selected design")
			}
			report, err := value.Object(raw)
			if err != nil {
				return agents.Response{}, err
			}
			report["summary"] = "Completed the first revision."
			report["evidence"] = append(value.List(report["evidence"]), "The issued design explicitly defers label repair until the first draft CI failure.")
			raw, err = value.Canonical(report)
			return agents.Response{Text: commentary, Structured: raw}, err
		case f.id + "/commit-preparation":
			inputs := value.Obj(f.observed[id]["inputs"])
			draft := value.Obj(inputs["first_draft"])
			implementation := value.Obj(f.observed[f.id+"/implementation"]["inputs"])
			checks := []struct {
				name string
				ok   bool
			}{
				{"schema", native.Agent.OutputSchema != nil},
				{"receipt guidance", strings.Contains(native.Agent.Instructions, "review the applicable scope and any supplied implementation_validation receipts")},
				{"staging guidance", strings.Contains(native.Agent.Instructions, "check explicitly deferred changes are absent")},
				{"current blocker guidance", strings.Contains(native.Agent.Instructions, "Use concerns only for unresolved material blockers of the assigned commit review.")},
				{"later checkpoint guidance", strings.Contains(native.Agent.Instructions, "Record expected later checkpoints and verified nonblocking scope observations in evidence or findings.")},
				{"incomplete guidance", strings.Contains(native.Agent.Instructions, "Mark the report incomplete for any unresolved material blocker.")},
				{"selected design", value.Obj(draft["selected_design"])["approach"] == staged},
				{"original request", value.Text(draft["original_request"]) && draft["original_request"] == implementation["original_request"]},
				{"original requirements", value.Equal(draft["requirements"], implementation["requirements"])},
				{"requirements digest", value.Text(draft["requirements_sha256"]) && draft["requirements_sha256"] == value.Obj(implementation["alternatives_evidence"])["requirements"]},
			}
			for _, check := range checks {
				if !check.ok {
					return agents.Response{}, fmt.Errorf("commit reviewer lost %s", check.name)
				}
			}
			return agents.Response{Text: commitCommentary, Structured: raw}, nil
		case f.id + "/pr-iteration/own_pr/0":
			if native.Agent.OutputSchema != nil || strings.Contains(native.Agent.Instructions, "first draft publication boundary") {
				return agents.Response{}, errors.New("first implementation report or stage escaped into ordinary PR iteration")
			}
		}
		if native.Agent.OutputSchema != nil {
			if strings.HasPrefix(id, "repo-decisions/maintenance/") {
				report, err := value.Object(raw)
				if err != nil {
					return agents.Response{}, err
				}
				delete(report, "boundaries")
				delete(report, "checklist")
				raw, err = value.Canonical(report)
				if err != nil {
					return agents.Response{}, err
				}
			}
			return agents.Response{Text: string(raw), Structured: raw}, nil
		}
		return agents.Response{Text: string(raw)}, nil
	}
	status, err := f.run(nil)
	implementation, iteration := f.id+"/implementation", f.id+"/pr-iteration/own_pr/0"
	if err != nil || !interrupted || x.creates != 1 || f.calls[implementation] != 1 || f.calls[iteration] != 0 || initialReport(status)["initial_publication_complete"] == true {
		t.Fatalf("first revision failed before the interrupted draft receipt: status=%v err=%v calls=%v", status, err, f.calls)
	}
	firstHead := value.String(value.Obj(x.created["head"])["sha"])
	if tree, err := tasks.Git(ctx, x.remote, "show", firstHead+":first.go"); err != nil || string(tree) != first {
		t.Fatalf("draft did not retain only first-stage source: %q %v", tree, err)
	}
	store := x.implementationStore(t)
	manifest, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := tasks.Key(store.Subject, implementation, semanticLeafSkill, nil)
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	saved, err := store.Saved(entry)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := restoredTerminal(saved, implementation)
	if err != nil {
		t.Fatal(err)
	}
	ref := terminal.NativeEvidence
	receipt, err := tasks.ValidateNativeReceipt(ctx, f.loc, implementation, ref)
	if err != nil || ref["output_contract"] != tasks.StructuredInitialDevelopmentVersion ||
		receipt["text"] != commentary || !value.Equal(receipt["structured"], terminal.Report) {
		t.Fatalf("implementation did not retain both original outputs with the exact contract: %v", err)
	}
	withoutContract := value.Clone(ref).(value.Map)
	delete(withoutContract, "output_contract")
	if _, err := tasks.ValidateNativeReceipt(ctx, f.loc, implementation, withoutContract); err == nil {
		t.Fatal("missing contract fell back to the native commentary")
	}

	plan, _, err := f.last.Workspace.ReconcileCommits(ctx)
	if err != nil || plan.Assessment["output_contract"] != tasks.StructuredCommitAssessmentVersion {
		t.Fatalf("draft lost its original structured commit review: %v", err)
	}
	commitReceipt, err := tasks.ValidateNativeReceipt(ctx, f.loc, f.id+"/commit-preparation", plan.Assessment)
	if err != nil || commitReceipt["text"] != commitCommentary {
		t.Fatalf("commit preparation did not preserve original SDK commentary: %v", err)
	}

	f.beforeDevelop = nil
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[iteration] != 0 || !strings.Contains(value.String(status["error"]), "published CI head/attempt is incomplete") {
		t.Fatalf("draft recovery did not wait on the original exact-head CI: %v %v", status, err)
	}
	pending = false
	status, err = f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.calls[implementation] != 1 || f.calls[f.id+"/commit-preparation"] != 1 || f.calls[iteration] != 1 || x.creates != 1 {
		t.Fatalf("exact terminal round did not continue with the deferred repair only: state=%v error=%v calls=%v err=%v", status["state"], status["error"], f.calls, err)
	}
	if tree, err := os.ReadFile(filepath.Join(f.last.Directory, "first.go")); err != nil || string(tree) != repaired {
		t.Fatalf("deferred repair did not land in iteration: %q %v", tree, err)
	}
	if retained, err := tasks.ValidateNativeReceipt(ctx, f.loc, implementation, ref); err != nil || !value.Equal(retained, receipt) {
		t.Fatalf("recovery changed the original implementation receipt: %v", err)
	}
}

func TestStructuredInitialDevelopmentCompletionOnlyIsReadOnly(t *testing.T) {
	t.Parallel()
	t.Run("inline", func(t *testing.T) { testStructuredInitialDevelopmentCompletion(t, false) })
	t.Run("paged-alternatives-proof", func(t *testing.T) { testStructuredInitialDevelopmentCompletion(t, true) })
}

func testStructuredInitialDevelopmentCompletion(t *testing.T, overflow bool) {
	t.Helper()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(ctx, f.directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "Fixture baseline"); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.NewImplementationStore(f.loc, "github.com/o/r", "", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		ID: f.id + "/implementation", Role: "implementation",
		Invocation:       config.Invocation{Instructions: initialDevelopmentInstructions},
		commitController: &Request{ID: f.id}, initialDevelopmentDraft: true,
		decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}},
	}
	requirements := value.Map{"source": "issue:7", "text": "Publish the first revision before repairing its label."}
	designs := value.Map{"whole": issueSolution("first", "smallest", 90)}
	proof := value.Map{"requirements": value.MustDigest(requirements), "choices": value.Map{"whole": "first"},
		"stages": value.Map{"assessment": "retained issue assessment", "comparison": "retained approach comparison"}}
	var rows []any
	if overflow {
		for i := range 17 {
			rows = append(rows, value.Map{"decision": value.Map{"id": fmt.Sprintf("commitment-%d", i), "status": "provisional",
				"constraint": strings.Repeat("Preserve every applicable requirement. ", 40)}, "applicability": "applicable"})
		}
		value.Obj(proof["stages"])["comparison"] = strings.Repeat("Retained original comparison stage proof. ", 185)
	}
	request.Inputs = value.Map{"requirements": requirements, "original_request": requirements["text"], "selected_designs": designs}
	request = request.withControllerEvidence("repository_decisions", value.Map{
		"commitments": rows, "proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources),
	}).withControllerEvidence("alternatives_evidence", proof)
	inputDigest := value.MustDigest(request.Inputs)
	report := completionFixtureReport(value.Map{
		"complete": true, "summary": "First stage completed.", "findings": []any{}, "evidence": []any{"issue:7"},
	})
	complete, err := value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range value.List(report["checklist"]) {
		row := value.Obj(raw)
		if row["id"] == "validation" {
			delete(row, "evidence")
		}
	}
	incomplete, err := value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	sdk := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: f.directory, Config: f.loader}
	runtime := &Runtime{Directory: f.directory, Locations: f.loc}
	sdk.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return runtime.RepositoryToolsContext(ctx, request.Role == "implementation", request)
	}
	primary, checks := 0, 0
	sdk.Backend = leafBackend(func(ctx context.Context, invocation agents.Request) (agents.Response, error) {
		wire, err := value.Object([]byte(invocation.Prompt))
		if err != nil {
			return agents.Response{}, err
		}
		inputs := value.Obj(wire["inputs"])
		if !value.Equal(inputDigest, value.MustDigest(request.Inputs)) ||
			!value.Equal(inputs["requirements"], requirements) || !value.Equal(inputs["selected_designs"], designs) {
			t.Fatal("implementation delivery changed requirements, selected design or durable inputs")
		}
		if overflow {
			delivery := value.Obj(inputs["alternatives_report_delivery"])
			ref := value.Obj(value.Obj(delivery["reports"])["alternatives_evidence"])
			if ref["sha256"] != value.MustDigest(proof) ||
				value.Obj(inputs["original_request"])["delivery_reference"] != "inputs.requirements.text" ||
				strings.Contains(invocation.Prompt, "Retained original comparison stage proof.") {
				t.Fatal("over-cap assignment lost the exact proof reference or repeated its contents")
			}
			reader := validationTool(t, invocation.Agent.Tools, "read_assigned_alternatives_report")
			page, err := reader.Execute(ctx, []byte(`{"report":"alternatives_evidence","field":"stages","offset":0}`))
			stages, _ := value.Canonical(proof["stages"])
			result := value.Obj(page)
			if err != nil || result["report_sha256"] != ref["sha256"] || result["sha256"] != value.Hash(stages) ||
				!strings.HasPrefix(string(stages), value.String(result["data"])) || !value.Text(result["data"]) {
				t.Fatalf("bounded proof read did not return the original stage evidence: %v", err)
			}
			if _, err := reader.Execute(ctx, []byte(`{"report":"assessment","offset":0}`)); err == nil {
				t.Fatal("implementation pager exposed an unassigned report")
			}
			if inputs["completion_only"] == true {
				primary := value.Obj(value.Obj(value.Obj(inputs["primary_assignment"])["request"])["inputs"])
				if value.Obj(primary["alternatives_evidence"])["delivery_reference"] != "inputs.alternatives_evidence" ||
					value.Obj(primary["selected_designs"])["delivery_reference"] != "inputs.selected_designs" {
					t.Fatal("completion wire repeated the primary proof or design")
				}
			}
		} else if inputs["alternatives_report_delivery"] != nil || !value.Equal(inputs["alternatives_evidence"], proof) ||
			inputs["original_request"] != requirements["text"] {
			t.Fatal("under-cap assignment did not retain its inline input shape")
		}
		if invocation.Agent.OutputSchema != nil {
			primary++
			return agents.Response{Text: "Original native progress text.", Structured: incomplete}, nil
		}
		checks++
		if !strings.Contains(invocation.Agent.Instructions, "retained assignment only") {
			return agents.Response{}, errors.New("completion did not use its narrow retained assignment")
		}
		for _, tool := range invocation.Agent.Tools {
			if tool.Name == "apply_file_effect" || tool.Name == "write_file" || tool.Name == "run_validation" {
				return agents.Response{}, errors.New("completion advertised an effect capability")
			}
		}
		return agents.Response{Text: string(complete)}, nil
	})
	definition := LeafDefinition{Store: store, Config: f.loader, Directory: f.directory,
		Execution: func(request Request) (value.Map, error) {
			return sdk.ExecutionIdentity(request, "offline-first-development"), nil
		}}
	worker := ManagedWorker{Worker: sdk, Store: store, Start: tasks.StartOptions{Run: f.id, Cycle: f.id},
		Spec: func(ctx context.Context, request Request) (value.Map, error) {
			return definition.spec(ctx, request, filepath.Join(f.runtime, ".universal-runtime"))
		}}
	out, err := worker.Execute(ctx, request)
	if out.Complete || primary != 1 || checks != 0 || err != nil {
		t.Fatalf("invalid checklist was released or lost its native call: primary=%d checks=%d err=%v", primary, checks, err)
	}
	original, err := tasks.ValidateNativeReceipt(ctx, f.loc, request.ID, out.NativeEvidence)
	if err != nil || original["text"] != "Original native progress text." || !value.Equal(original["structured"], report) {
		t.Fatalf("incomplete structured primary was not retained: %v", err)
	}
	checked, err := worker.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request)
	if err != nil || !checked.Complete || primary != 1 || checks != 1 || !value.Equal(checked.NativeEvidence, out.NativeEvidence) {
		t.Fatalf("completion did not reuse the exact structured primary: primary=%d checks=%d err=%v", primary, checks, err)
	}
}
