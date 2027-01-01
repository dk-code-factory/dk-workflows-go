package workflow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type repairEvidenceAPI struct {
	github.API
	read func(context.Context, string, int) ([]byte, bool, error)
	call func(context.Context, string, string, value.Map) (any, error)
}

func (a repairEvidenceAPI) CIResource(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	return a.read(ctx, path, limit)
}
func (a repairEvidenceAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	if a.call != nil {
		return a.call(ctx, method, path, body)
	}
	return a.API.Call(ctx, method, path, body)
}

func newCIRepairFixture(t *testing.T, kind string) *initialFixture {
	t.Helper()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Review the current CI repair source.", "role": "reviewer"}}, []any{value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"timeout_seconds": 30, "poll_interval_seconds": 1}}})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "repair.go", Content: "package first\n", Mode: 0644}}
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, 1, false)
		if _, err := tasks.Git(context.Background(), x.remote, "show", head+":repair.go"); err == nil {
			value.Obj(checks[0])["conclusion"] = "success"
			value.Obj(jobs[0])["conclusion"] = "success"
			value.Obj(runs[0])["conclusion"] = "success"
		}
		return checks, runs, jobs
	}
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		base := r.API
		r.API = repairEvidenceAPI{API: base, read: func(_ context.Context, path string, limit int) ([]byte, bool, error) {
			if !strings.HasSuffix(path, "/logs") || limit > 16<<10 {
				return nil, false, errors.New("unexpected evidence resource")
			}
			return []byte("FAIL TestRegression: wrong result\n"), false, nil
		}, call: func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if path == "repos/o/r/actions/jobs/100" {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return nil, err
				}
				return value.Map{"id": 100, "run_id": 11, "run_attempt": 1, "head_sha": head, "name": "failed", "status": "completed", "conclusion": "failure", "steps": []any{value.Map{"name": "TestRegression", "number": 3, "conclusion": "failure"}}}, nil
			}
			if strings.Contains(path, "/artifacts?") {
				return value.Map{"total_count": 0, "artifacts": []any{}}, nil
			}
			return base.Call(ctx, method, path, body)
		}}
		return nil
	}
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if strings.HasSuffix(id, "/diagnosis") {
			evidence := value.Obj(value.Obj(x.f.observed[id]["inputs"])["ci_failure_evidence"])
			failure := value.Obj(value.List(evidence["failures"])[0])
			report["diagnoses"] = []any{value.Map{"name": failure["name"], "kind": kind, "reason": "TestRegression fails with wrong result in the supplied log.", "named_failures": []any{"TestRegression"}, "references": []any{failure["log_ref"]}}}
			if kind == "rerun" {
				row := value.Obj(value.List(report["diagnoses"])[0])
				row["reason"] = "The runner disconnected before fetching any PR changes."
				row["named_failures"] = []any{"checkout"}
			}
		}
		return report
	}
	return x
}
func TestDiagnosisKinds(t *testing.T) {
	t.Parallel()
	const logRef = "repos/o/r/actions/jobs/100/logs"
	evidence := value.Map{"failures": []any{value.Map{"name": "failed", "log_ref": logRef}}}
	for _, test := range []struct {
		kind      string
		wantRerun bool
		wantError string
	}{
		{kind: "code"},
		{kind: "format"},
		{kind: "rerun", wantRerun: true},
		{kind: "unknown", wantError: "unknown CI failure remains incomplete"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			t.Parallel()
			report := value.Map{"diagnoses": []any{value.Map{
				"name": "failed", "kind": test.kind, "reason": "The log identifies the failure.",
				"named_failures": []any{"TestRegression"}, "references": []any{logRef},
			}}}
			for _, malformed := range []any{"unresolved", value.Map{"reason": "unresolved"}} {
				if _, err := diagnosisKinds(value.Merge(report, value.Map{"concerns": malformed}), evidence); err == nil {
					t.Fatal("invalid concerns allowed diagnosis", malformed)
				}
			}
			rerun, err := diagnosisKinds(report, evidence)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) || rerun {
					t.Fatalf("diagnosisKinds = (%t, %v), want refusal containing %q", rerun, err, test.wantError)
				}
			} else if err != nil || rerun != test.wantRerun {
				t.Fatalf("diagnosisKinds = (%t, %v), want (%t, nil)", rerun, err, test.wantRerun)
			}
		})
	}
}

func TestCIDiagnosisGuidancePreservesLegacyCaptureAndBlockers(t *testing.T) {
	t.Parallel()
	const logRef = "repos/o/r/actions/jobs/100/logs"
	evidence := value.Map{"failures": []any{value.Map{"name": "failed", "log_ref": logRef}}}
	runtime := Runtime{}
	request := ciChild(Request{}, "diagnosis", "reviewer", "Classify the failed job.", value.Map{ciDiagnosisEvidence: evidence})
	legacy, err := runtime.bindCIDiagnosis(context.Background(), request, Request{}, evidence, tasks.StructuredCIRepairDiagnosisVersion, false)
	if err != nil {
		t.Fatal(err)
	}
	current, err := runtime.bindCIDiagnosis(context.Background(), request, Request{}, evidence, tasks.StructuredCIRepairDiagnosisVersion, true)
	if err != nil {
		t.Fatal(err)
	}
	oldSchema, oldErr := ciDiagnosisOutputSchema(legacy)
	newSchema, newErr := ciDiagnosisOutputSchema(current)
	if oldErr != nil || newErr != nil {
		t.Fatal(oldErr, newErr)
	}
	concerns := value.Obj(value.Obj(newSchema["properties"])["concerns"])
	if legacy.Invocation.Instructions != request.Invocation.Instructions ||
		!strings.Contains(current.Invocation.Instructions, "Return concerns as an empty array when no current blocker remains.") ||
		!strings.Contains(value.String(concerns["description"]), "Unresolved material blockers of the assigned current diagnosis") {
		t.Fatal("Current guidance was missing or changed the retained prompt")
	}
	delete(concerns, "description")
	if !value.Equal(oldSchema, newSchema) {
		t.Fatal("The new guidance changed native output shape or another field")
	}
	report := value.Map{"complete": true, "diagnoses": []any{value.Map{
		"name": "failed", "kind": "code", "reason": "The selected assertion failed.", "named_failures": []any{"TestRegression"},
		"references": []any{logRef},
	}}, "evidence": []any{"The baseline scope is resolved. Repair and the next CI observation are later checkpoints."},
		"concerns": []any{}}
	if rerun, err := diagnosisKinds(report, evidence); err != nil || rerun {
		t.Fatal("Verified diagnosis with later checkpoints did not permit a code repair", err)
	}
	report["concerns"] = []any{"The exact CI evidence leaves a material competing failure unexplained."}
	if _, err := diagnosisKinds(report, evidence); err == nil {
		t.Fatal("A genuine current blocker was accepted despite a complete flag and named coverage")
	}
}

type repairLogTailAPI struct {
	repairEvidenceAPI
	log string
}

func (a repairLogTailAPI) CIJobLogTail(_ context.Context, path string, limit int) (github.CIJobLogTail, error) {
	if path != "repos/o/r/actions/jobs/100/logs" || limit != 16<<10 {
		return github.CIJobLogTail{}, errors.New("unexpected job or log limit")
	}
	return github.CIJobLogTail{
		Bytes: []byte(a.log[len(a.log)-limit:]), Total: int64(len(a.log)), SHA256: value.Hash([]byte(a.log)),
	}, nil
}

func TestCIRepairCodexUsesExactLogTailAndRetainsRawDiagnosis(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	draft := enableDraftFixture(x)
	const decisive = "--- FAIL: TestRegression\n"
	log := strings.Repeat("unrelated setup output\n", 900) + decisive
	const logLimit = 16 << 10
	if strings.Contains(log[:logLimit], decisive) {
		t.Fatal("the legacy log prefix would already identify the failure")
	}
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		if r.PR != "" {
			api := r.API.(repairEvidenceAPI)
			api.read = func(context.Context, string, int) ([]byte, bool, error) {
				return []byte(log[:logLimit]), true, nil
			}
			r.API = repairLogTailAPI{repairEvidenceAPI: api, log: log}
			r.Validation = &ValidationBroker{Config: r.Engine.Config, Repository: r.Repository, Directory: r.Directory}
		}
		return nil
	}
	var diagnosis, original string
	var firstEvidence value.Map
	x.f.nativeCall = func(_ context.Context, id string, native agents.Request) error {
		if !strings.HasSuffix(id, "/diagnosis") {
			return nil
		}
		diagnosis = id
		inputs := value.Obj(x.f.observed[id]["inputs"])
		scope := value.Obj(inputs["ci_diagnosis_scope"])
		evidence := value.Obj(inputs[ciDiagnosisEvidence])
		row := value.Obj(value.List(evidence["failures"])[0])
		window := value.Obj(row["log_window"])
		if native.Agent.Provider != agents.Codex || native.Agent.OutputSchema != nil ||
			value.Obj(scope["requirements"]) == nil || value.Obj(scope["selected_design"]) == nil ||
			!strings.Contains(native.Agent.Instructions, "Local tests are assigned to implementation") ||
			!strings.Contains(native.Agent.Instructions, "Include findings, evidence and concerns as arrays") ||
			!strings.Contains(native.Agent.Instructions, "Return concerns as an empty array") {
			return errors.New("Codex diagnosis lost the raw contract, verified scope or read-only instructions")
		}
		if row["logs"] != log[len(log)-logLimit:] || row["truncated"] != true ||
			!value.Equal(window["start_byte"], len(log)-logLimit) ||
			!value.Equal(window["total_bytes"], len(log)) || window["raw_sha256"] != value.Hash([]byte(log)) ||
			row["log_ref"] != "repos/o/r/actions/jobs/100/logs" {
			return errors.New("Codex diagnosis did not receive the exact bounded job log tail")
		}
		policy := false
		for _, tool := range native.Agent.Tools {
			switch tool.Name {
			case "validation_policy":
				policy = true
			case "run_validation", "refresh_validation", "validation_receipt", "apply_file_effect":
				return fmt.Errorf("diagnosis exposed out-of-role tool %s", tool.Name)
			}
		}
		if !policy || firstEvidence != nil && !value.Equal(evidence, firstEvidence) {
			return errors.New("the read-only policy or exact CI evidence changed on retry")
		}
		firstEvidence = evidence
		return nil
	}
	x.f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
		if id == diagnosis {
			if x.f.calls[id] == 1 {
				report, err := value.Object(raw)
				if err != nil {
					return agents.Response{}, err
				}
				value.Obj(value.List(report["diagnoses"])[0])["references"] = []any{"another-job/logs"}
				raw, err = value.Canonical(report)
				return agents.Response{Text: string(raw)}, err
			}
			original = " " + string(raw) + "\n"
			return agents.Response{Text: original}, nil
		}
		response := agents.Response{Text: string(raw)}
		if native.Agent.OutputSchema != nil {
			response.Structured = raw
		}
		return response, nil
	}
	status, err := x.f.run(nil)
	if err != nil || diagnosis == "" || !strings.Contains(fmt.Sprint(status), "unsupported failure or log reference") ||
		x.f.calls[strings.TrimSuffix(diagnosis, "/diagnosis")+"/implementation"] != 0 || len(repairOperations(t, x)) != 0 {
		t.Fatalf("wrong log reference did not stop diagnosis before edits: %v, %v", status["error"], err)
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.f.calls[diagnosis] != 2 ||
		x.f.calls[x.f.id+"/implementation"] != 1 || x.creates != 1 || draft.ready != 1 {
		t.Fatalf("same-run raw Codex repair did not finish: %v, %v", status["error"], err)
	}
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	err = control.InspectPolicies(context.Background(), func(state value.Map) error {
		rounds := value.Obj(value.Obj(state["go_ci_repairs"])["rounds"])
		task := strings.TrimSuffix(diagnosis, "/diagnosis")
		if len(rounds) != 1 || value.Obj(rounds[strings.TrimPrefix(task, x.f.id+"/ci-repair/")])["diagnosis_output"] != ciDiagnosisRawVersion {
			return errors.New("retry did not retain the single pinned Codex round")
		}
		row := value.Obj(value.Obj(state["tasks"])[diagnosis])
		raw, err := control.Outcome(row)
		if err != nil {
			return err
		}
		report, err := value.Object(raw)
		if err != nil {
			return err
		}
		ref := value.Obj(report["native_evidence"])
		envelope, err := tasks.ValidateNativeReceipt(context.Background(), x.f.loc, diagnosis, ref)
		if err != nil || row["state"] != "succeeded" || ref["output_contract"] != nil || envelope["text"] != original {
			return fmt.Errorf("accepted Codex diagnosis did not preserve its exact raw receipt: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCIRepairCodexAuthenticatesRawImplementationBeforeReuse(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	draft := enableDraftFixture(x)
	effects := x.f.iterationEffects
	x.f.iterationEffects = nil
	var implementation, original string
	x.f.nativeCall = func(_ context.Context, id string, native agents.Request) error {
		if !strings.Contains(id, "/ci-repair/") || !strings.HasSuffix(id, "/implementation") {
			return nil
		}
		implementation = id
		inputs := value.Obj(x.f.observed[id]["inputs"])
		if native.Agent.Provider != agents.Codex || native.Agent.OutputSchema != nil ||
			value.Obj(inputs["diagnosis"])["complete"] != true || value.Obj(inputs[ciDiagnosisEvidence]) == nil ||
			!strings.Contains(native.Agent.Instructions, "Record the repaired-head CI and readiness checks as later checkpoints in evidence") ||
			!strings.Contains(native.Agent.Instructions, "Use [] for findings and concerns") {
			return errors.New("repair lacks the scoped Codex report contract")
		}
		return nil
	}
	x.f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
		switch {
		case native.Agent.OutputSchema != nil:
			return agents.Response{Text: string(raw), Structured: raw}, nil
		case id != implementation:
			return agents.Response{Text: string(raw)}, nil
		}
		report, err := value.Object(raw)
		if err != nil {
			return agents.Response{}, err
		}
		if x.f.calls[id] == 1 {
			report["concerns"] = []any{"A required current verification is missing."}
		} else {
			report["evidence"] = []any{"The assigned repair is complete. Repaired-head CI remains a controller checkpoint."}
		}
		raw, err = value.Canonical(report)
		original = " " + string(raw) + "\n"
		return agents.Response{Text: original}, err
	}
	run, err := x.f.run(nil)
	if err != nil || implementation == "" || !strings.Contains(fmt.Sprint(run), "completed CI repair must have no unresolved findings or concerns") ||
		len(repairOperations(t, x)) != 0 {
		t.Fatalf("complete raw report with a material concern did not block publication: %v, %v", run["error"], err)
	}
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := control.InspectPolicies(context.Background(), func(state value.Map) error {
		task := value.Obj(value.Obj(state["tasks"])[implementation])
		if task["state"] != "blocked" {
			return errors.New("rejected native report was retained as a successful repair")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	x.f.iterationEffects = effects
	run, err = x.f.run(&tasks.Continuation{Retry: true})
	diagnosis := strings.TrimSuffix(implementation, "/implementation") + "/diagnosis"
	if err != nil || iterationReport(run)["iteration_complete"] != true ||
		x.f.calls[implementation] != 2 || x.f.calls[diagnosis] != 1 ||
		x.f.calls[x.f.id+"/implementation"] != 1 || x.creates != 1 || draft.ready != 1 {
		t.Fatalf("ordinary continuation did not preserve the round and accepted diagnosis: %v, %v", run["error"], err)
	}
	if err := control.InspectPolicies(context.Background(), func(state value.Map) error {
		rounds := value.Obj(value.Obj(state["go_ci_repairs"])["rounds"])
		if len(rounds) != 1 {
			return errors.New("same-run continuation created a second repair round")
		}
		for _, v := range rounds {
			round := value.Obj(v)
			ref := value.Obj(round["implementation"])
			envelope, e := tasks.ValidateNativeReceipt(context.Background(), x.f.loc, implementation, ref)
			if e != nil || ref["output_contract"] != nil || round["implementation_guidance"] != ciRepairRawImplementationVersion ||
				envelope["text"] != original {
				return fmt.Errorf("published repair lost the exact raw implementation receipt: %w", e)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCIRepairClaudeAcceptsExactStructuredDiagnosis(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	draft := enableDraftFixture(x)
	x.f.nativeModel = "claude-sonnet-fixture"
	const published = "package first\nfunc label() string { return \"one\" }\n"
	const repaired = "package first\nfunc label() string { return \"two\" }\n"
	x.f.implementationEffects = []fileEffect{{Kind: "add", Path: "first.go", Content: published, Mode: 0644}}
	x.f.iterationEffects = []fileEffect{{Kind: "modify", Path: "first.go", Expected: value.Hash([]byte(published)), ExpectedMode: 0644, Content: repaired, Mode: 0644}}
	x.f.commitReport = func(inputs value.Map) value.Map {
		if len(value.List(value.Obj(inputs["whole_series"])["commits"])) == 0 {
			return value.Map{"groups": []any{value.Map{"paths": inputs["owned_changes"], "message": "Prepare first step\n\nKeep the label at one.\n"}}}
		}
		return value.Map{"groups": []any{value.Map{"paths": inputs["owned_changes"], "message": "Correct the label in the repair\n"}}}
	}
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, 1, false)
		if raw, err := tasks.Git(context.Background(), x.remote, "show", head+":first.go"); err == nil && string(raw) == repaired {
			for _, rows := range [][]any{checks, runs, jobs} {
				value.Obj(rows[0])["conclusion"] = "success"
			}
		}
		return checks, runs, jobs
	}
	const original = "Reviewed the exact failed CI job.\n"
	const commitText = "I checked the existing commit and the pending worktree.\n```json\n{\"complete\":false}\n```"
	var assignment, repair, repairText, commit string
	var commitScope value.Map
	x.f.nativeCall = func(ctx context.Context, id string, native agents.Request) error {
		if strings.Contains(id, "/ci-repair/") && strings.HasSuffix(id, "/commit-preparation") {
			commit = id
			inputs := value.Obj(x.f.observed[id]["inputs"])
			scope, series := value.Obj(inputs[ciRepairCommitReviewInput]), value.Obj(inputs["whole_series"])
			head, tree := value.String(series["head"]), value.String(series["tree"])
			if native.Agent.Provider != agents.Claude || !value.Equal(native.Agent.OutputSchema, commitAssessmentOutputSchema()) {
				return errors.New("commit reviewer lost its existing Claude schema")
			}
			if scope["published_head"] != head || scope["published_tree"] != tree || scope["published_series_sha256"] != value.MustDigest(series) ||
				len(value.List(scope["failed_workflows"])) != 1 {
				return errors.New("commit reviewer lost the original published series and attempts")
			}
			if scope["candidate_workspace_sha256"] != value.MustDigest(inputs["workspace"]) {
				return fmt.Errorf("commit reviewer lost pending workspace hash %v vs %s", scope["candidate_workspace_sha256"], value.MustDigest(inputs["workspace"]))
			}
			purpose := value.Obj(scope["post_failure_purpose"])
			firstDraft := value.Obj(value.Obj(x.f.observed[x.f.id+"/commit-preparation"]["inputs"])["first_draft"])
			workflows := value.List(scope["failed_workflows"])
			for _, assertion := range []struct {
				name string
				ok   bool
			}{
				{"guidance", scope["guidance"] == ciRepairCommitPostFailureVersion},
				{"attempt", len(workflows) == 1 && value.Equal(value.Obj(workflows[0])["run_id"], 11) && value.Equal(value.Obj(workflows[0])["attempt"], 1)},
				{"alternatives evidence", purpose["alternatives_evidence_sha256"] == value.MustDigest(inputs["development_alternatives"])},
				{"requirements digest", value.Text(purpose["requirements_sha256"]) && purpose["requirements_sha256"] == firstDraft["requirements_sha256"]},
				{"requirements", value.Equal(purpose["requirements"], firstDraft["requirements"])},
				{"selected design", value.Equal(purpose["selected_design"], firstDraft["selected_design"])},
				{"phase", strings.Contains(native.Agent.Instructions, "Review the pending change at the post-failure repair boundary")},
				{"decision gates", strings.Contains(native.Agent.Instructions, "Respect confirmed applicable constraints")},
			} {
				if !assertion.ok {
					return fmt.Errorf("commit reviewer lost its post-failure %s", assertion.name)
				}
			}
			if commitScope != nil && !value.Equal(commitScope, scope) {
				return errors.New("repair continuation changed its failed attempt or governing purpose")
			}
			commitScope = scope
			if !strings.Contains(native.Agent.Instructions, "whole_series is existing published history") ||
				!strings.Contains(value.String(value.Obj(value.List(series["commits"])[0])["message"]), "Keep the label at one.") {
				return errors.New("commit reviewer lost phase instructions or the earlier commit message")
			}
			var read agents.Tool
			for _, tool := range native.Agent.Tools {
				switch tool.Name {
				case "read_file":
					read = tool
				case "run_validation", "refresh_validation", "validation_receipt", "apply_file_effect":
					return fmt.Errorf("commit reviewer exposed out-of-role tool %s", tool.Name)
				}
			}
			if read.Execute == nil {
				return errors.New("commit reviewer lacks scoped source access")
			}
			for _, sample := range []struct {
				args value.Map
				want string
				kind string
			}{
				{value.Map{"path": "first.go", "commit": head}, published, "published_commit"},
				{value.Map{"path": "first.go"}, repaired, "pending_worktree"},
				{value.Map{"path": "first.go", "commit": "HEAD"}, "", ""},
				{value.Map{"path": "first.go", "commit": nil}, "", ""},
				{value.Map{"path": "first.go", "commit": series["base"]}, "", ""},
				{value.Map{"path": "../first.go", "commit": head}, "", ""},
			} {
				raw, err := value.Canonical(sample.args)
				if err != nil {
					return err
				}
				got, err := read.Execute(ctx, raw)
				if sample.kind == "" {
					if err == nil {
						return errors.New("commit read accepted an unassigned revision or path")
					}
					continue
				}
				row := value.Obj(got)
				if err != nil || row["source"] != sample.kind || row["sha256"] != value.Hash([]byte(sample.want)) ||
					sample.kind == "published_commit" && (row["commit"] != head || row["tree"] != tree) {
					return fmt.Errorf("read did not return exact %s source: %w", sample.kind, err)
				}
			}
			return nil
		}
		if strings.Contains(id, "/ci-repair/") && strings.HasSuffix(id, "/implementation") {
			repair = id
			fields := value.Obj(native.Agent.OutputSchema["properties"])
			inputs := value.Obj(x.f.observed[id]["inputs"])
			if native.Agent.Provider != agents.Claude || value.Obj(fields["concerns"])["type"] != "array" ||
				value.Obj(inputs[ciDiagnosisEvidence]) == nil || value.Obj(inputs["diagnosis"])["complete"] != true ||
				!strings.Contains(native.Agent.Instructions, "resolved failure, applied change, and current validation receipts in evidence") ||
				!strings.Contains(native.Agent.Instructions, "use refresh_validation if an existing recipe needs refresh") {
				return errors.New("CI repair lost its typed report, consumed diagnosis or existing validation path")
			}
			return nil
		}
		if !strings.HasSuffix(id, "/diagnosis") {
			return nil
		}
		assignment = id
		fields := value.Obj(native.Agent.OutputSchema["properties"])
		rows := value.Obj(value.Obj(fields["diagnoses"])["items"])
		name := value.Obj(value.Obj(rows["properties"])["name"])
		inputs := value.Obj(x.f.observed[id]["inputs"])
		scope := value.Obj(inputs["ci_diagnosis_scope"])
		concerns := value.Obj(fields["concerns"])
		if native.Agent.Provider != agents.Claude || !value.Equal(name["enum"], []string{"failed"}) ||
			value.Obj(scope["requirements"]) == nil || value.Obj(scope["selected_design"]) == nil ||
			!strings.Contains(native.Agent.Instructions, "Local tests are assigned to implementation") ||
			!strings.Contains(native.Agent.Instructions, "later implementation, test, CI, and readiness checkpoints in evidence") ||
			!strings.Contains(value.String(concerns["description"]), "Unresolved material blockers") {
			return errors.New("diagnosis omitted the scoped evidence, role or exact named job")
		}
		for _, tool := range native.Agent.Tools {
			switch tool.Name {
			case "run_validation", "refresh_validation", "validation_receipt", "apply_file_effect":
				return fmt.Errorf("diagnosis exposed out-of-role tool %s", tool.Name)
			}
		}
		return nil
	}
	x.f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
		if native.Agent.OutputSchema == nil {
			return agents.Response{Text: string(raw)}, nil
		}
		report, err := value.Object(raw)
		if err != nil {
			return agents.Response{}, err
		}
		if !value.Text(report["summary"]) {
			report["summary"] = "Completed the assigned fixture checks."
		}
		if strings.HasPrefix(id, "repo-decisions/maintenance/") {
			delete(report, "boundaries")
			delete(report, "checklist")
		}
		if id == assignment || id == repair {
			report["concerns"] = []any{}
		}
		if id == commit && x.f.calls[id] == 1 {
			report["complete"] = false
			report["concerns"] = []any{"The current review could not establish a required published commit trailer."}
		}
		raw, err = value.Canonical(report)
		text := string(raw)
		if id == assignment {
			text = original
		} else if id == commit {
			text = commitText
		} else if id == repair {
			text = "The assigned repair and its validation are complete.\n\n" +
				strings.Repeat("`", 3) + "json\n" + string(raw) + "\n" + strings.Repeat("`", 3) + "\n"
			repairText = text
		}
		return agents.Response{Text: text, Structured: raw}, err
	}
	status, err := x.f.run(nil)
	if err != nil || assignment == "" || repair == "" || commit == "" || commitScope == nil ||
		iterationReport(status)["iteration_complete"] != false || len(repairOperations(t, x)) != 0 {
		t.Fatalf("unresolved concern did not stop commit preparation: %v, %v", status["error"], err)
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || assignment == "" || repair == "" || commit == "" || iterationReport(status)["iteration_complete"] != true {
		t.Fatalf("structured reports did not permit the managed repair: %s, %s, %s, %v, %v", assignment, repair, commit, status["error"], err)
	}
	if x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[assignment] != 1 || x.f.calls[repair] != 1 || x.f.calls[commit] != 2 {
		t.Fatalf("repair commit continuation unnecessarily repeated earlier work: %v", x.f.calls)
	}
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	retained := map[string]value.Map{}
	if err = control.InspectPolicies(context.Background(), func(state value.Map) error {
		for _, id := range []string{assignment, repair, commit} {
			row := value.Obj(value.Obj(state["tasks"])[id])
			if row["state"] != "succeeded" {
				return fmt.Errorf("CI repair task %s did not retain its success", id)
			}
			raw, err := control.Outcome(row)
			if err != nil {
				return err
			}
			retained[id], err = value.Object(raw)
			if err != nil {
				return err
			}
		}
		for _, raw := range value.Obj(value.Obj(state["go_ci_repairs"])["rounds"]) {
			round := value.Obj(raw)
			if round["task"] == strings.TrimSuffix(repair, "/implementation") &&
				round["diagnosis_guidance"] == ciDiagnosisCurrentBlockersVersion &&
				round["implementation_output"] == tasks.StructuredCIRepairImplementationVersion &&
				round["commit_assessment_output"] == tasks.StructuredCIRepairCommitAssessmentVersion &&
				round["commit_assessment_guidance"] == ciRepairCommitPostFailureVersion &&
				value.Equal(round["implementation"], retained[repair]["native_evidence"]) && value.Text(round["operation"]) {
				return nil
			}
		}
		return errors.New("published repair did not use its exact retained native implementation")
	}); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ assignment, text, contract string }{
		{assignment, original, tasks.StructuredCIRepairDiagnosisVersion},
		{repair, repairText, tasks.StructuredCIRepairImplementationVersion},
		{commit, commitText, tasks.StructuredCIRepairCommitAssessmentVersion},
	} {
		ref := value.Obj(retained[check.assignment]["native_evidence"])
		envelope, err := tasks.ValidateNativeReceipt(context.Background(), x.f.loc, check.assignment, ref)
		output, projectionErr := tasks.ValidateNativeReceiptOutput(context.Background(), x.f.loc, check.assignment, ref)
		if err != nil || projectionErr != nil || envelope["text"] != check.text || ref["output_contract"] != check.contract ||
			value.Hash(output) != value.MustDigest(retained[check.assignment]["report"]) {
			t.Fatalf("%s did not preserve the exact original channels: %v, %v", check.assignment, err, projectionErr)
		}
		legacy := value.Clone(ref).(value.Map)
		delete(legacy, "output_contract")
		if _, err := tasks.ValidateNativeReceipt(context.Background(), x.f.loc, check.assignment, legacy); err == nil {
			t.Fatal("Structured receipt was accepted as a raw primary")
		}
	}
	if _, err := DecodeReport(repairText); err == nil {
		t.Fatal("The regression did not exercise an invalid legacy raw report")
	}
	pushes := 0
	for _, op := range repairOperations(t, x) {
		if value.Obj(op["request"])["kind"] == "ci-repair-push" && op["status"] == "verified" {
			pushes++
		}
	}
	if pushes != 1 || x.creates != 1 || draft.ready != 1 {
		t.Fatalf("repair publication counts: pushes=%d, drafts=%d, ready=%d", pushes, x.creates, draft.ready)
	}
}

func TestCIRepairStructuredImplementationKeepsBothCapsAndBlockers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		want string
	}{
		{"oversized-raw", "output exceeds reserved 8 KB"},
		{"oversized-structured", "output exceeds reserved 8 KB"},
		{"missing-structured", "structured output"},
		{"finding", "no unresolved findings or concerns"},
		{"concern", "no unresolved findings or concerns"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newNativeContinuationFixture(t)
			request := Request{
				ID: f.id + "/ci-repair/" + strings.Repeat("a", 64) + "/implementation", Role: "implementation",
				commitController:                 &Request{development: &developmentAuthority{ID: f.id}},
				structuredCIRepairImplementation: true, nativeOutputSchema: ciRepairImplementationOutputSchema(),
				Checklist: tasks.CompletionChecklist(), Validate: validateCompletedCIRepairReport,
			}
			request = request.withControllerEvidence(ciDiagnosisEvidence, value.Map{"head": "pinned-head"}).
				withControllerEvidence("diagnosis", value.Map{"complete": true})
			report := completionFixtureReport(value.Map{"complete": true, "summary": "Repaired the assigned failure.",
				"findings": []any{}, "concerns": []any{}, "evidence": []any{"Exact repair and validation evidence."}})
			switch test.name {
			case "oversized-structured":
				report["summary"] = strings.Repeat("x", 8193)
			case "finding":
				report["findings"] = []any{"Unrelated code still fails."}
			case "concern":
				report["concerns"] = []any{"The required smoke validation did not pass."}
			}
			body, err := value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			native := agents.Response{Text: "Original SDK commentary.", Structured: body}
			if test.name == "oversized-raw" {
				native.Text = strings.Repeat("x", 8193)
			}
			if test.name == "missing-structured" {
				native.Text, native.Structured = string(body), nil
			}
			sdk := SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: f.directory, Config: f.loader,
				Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) { return native, nil })}
			out, err := sdk.Execute(context.Background(), request)
			if out.Complete || err == nil || !strings.Contains(err.Error(), test.want) || out.NativeReceipt["text"] != native.Text {
				t.Fatalf("accepted or changed rejected native evidence: want %q, got %v", test.want, err)
			}
		})
	}
}

func TestCIRepairUnknownDiagnosisBlocksEdits(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "unknown")
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != false || !strings.Contains(fmt.Sprint(status), "CI repair incomplete") {
		t.Fatal(status, err)
	}
	for id := range x.f.calls {
		if strings.Contains(id, "/ci-repair/") && strings.HasSuffix(id, "/implementation") {
			t.Fatal("unknown diagnosis dispatched repair", id)
		}
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !os.IsNotExist(err) {
		t.Fatal("incomplete diagnosis edited source", err)
	}
}

func zippedFormat(t *testing.T, patch remoteFormatPatch) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create("format-patch.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(f).Encode(patch); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestCIRemoteFormattingBindsSourceTreeAndBlob(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	head, err := gitstate.Resolve(context.Background(), f.directory, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := gitstate.Resolve(context.Background(), f.directory, "HEAD", "tree")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("modify.go", filepath.Join(f.directory, "format-link.go")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "format-link.go"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Add formatter symlink fixture"}} {
		if _, err = tasks.Git(context.Background(), f.directory, args...); err != nil {
			t.Fatal(err)
		}
	}
	head, err = gitstate.Resolve(context.Background(), f.directory, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	tree, err = gitstate.Resolve(context.Background(), f.directory, "HEAD", "tree")
	if err != nil {
		t.Fatal(err)
	}
	patch := remoteFormatPatch{Version: 1, Head: head, Tree: tree, Effects: []fileEffect{{Kind: "modify", Path: "modify.go", Expected: value.Hash([]byte("before\n")), ExpectedMode: 0644, Content: "after\n", Mode: 0644}}}
	raw := zippedFormat(t, patch)
	f.runtime.API = repairEvidenceAPI{read: func(context.Context, string, int) ([]byte, bool, error) { return raw, false, nil }}
	evidence := value.Map{"head": head, "artifacts": []any{value.Map{"name": "dk-format-patch", "expired": false, "size": len(raw), "ref": "artifact"}}}
	if got, err := f.runtime.remoteFormatting(context.Background(), evidence); err != nil || got.Tree != tree {
		t.Fatal(got, err)
	}
	for _, change := range []string{"tree", "blob", "traversal", "symlink"} {
		next := patch
		next.Effects = append([]fileEffect{}, patch.Effects...)
		if change == "tree" {
			next.Tree = strings.Repeat("a", 40)
		} else if change == "blob" {
			next.Effects[0].Expected = strings.Repeat("a", 64)
		} else if change == "traversal" {
			next.Effects[0].Path = "../modify.go"
		} else {
			next.Effects[0].Path = "format-link.go"
			next.Effects[0].Expected = value.Hash([]byte("modify.go"))
		}
		raw = zippedFormat(t, next)
		if got, err := f.runtime.remoteFormatting(context.Background(), evidence); err == nil {
			t.Fatal("accepted invalid formatter source", change, got)
		} else if change == "symlink" && !strings.Contains(err.Error(), "original mode mismatch") {
			t.Fatal("symlink case did not reach Git mode guard", err)
		}
	}
}

func TestCIRepairRetainsAndExhaustsOriginalRoundBudget(t *testing.T) {
	t.Parallel()
	r, _, request := integrationRuntime(t)
	r.Engine.Worker = &ManagedWorker{Worker: &SDKWorker{Provider: agents.Claude}}
	var err error
	r.Effects, err = tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	pending := false
	request = integrationCIRound(t, r, request, &pending)
	ctx := context.WithValue(context.Background(), suggestionPolicyKey{}, suggestionPolicy{Owner: "dk-workflows:dk-pr-fix", Options: value.Map{"limits": value.Map{"review_cycles": 1}}})
	snapshot := value.Map{"head": "one", "workflows": []any{value.Map{"run_id": 11, "attempt": 1}}}
	first, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil || first["diagnosis_guidance"] != ciDiagnosisCurrentBlockersVersion || first["commit_assessment_output"] != tasks.StructuredCIRepairCommitAssessmentVersion ||
		first["commit_assessment_guidance"] != ciRepairCommitPostFailureVersion {
		t.Fatal("New typed diagnosis did not pin its guidance", err)
	}
	again, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil || !value.Equal(first, again) {
		t.Fatal("resume reset reservation", first, again, err)
	}
	// A V43-style round already reserved structured commit assessment with the
	// old context. Reopening it must not introduce a new guidance version.
	if err = request.development.Control.PolicyControl(ctx, func(state value.Map) error {
		row := value.Obj(value.Obj(value.Obj(state["go_ci_repairs"])["rounds"])[value.String(first["key"])])
		delete(row, "commit_assessment_guidance")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	delete(first, "commit_assessment_guidance")
	legacyReview, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil || !value.Equal(first, legacyReview) {
		t.Fatal("resume rebound the prior typed commit review", legacyReview, err)
	}
	// Simulate a retained typed round written before guidance and commit review were versioned.
	if err = request.development.Control.PolicyControl(ctx, func(state value.Map) error {
		row := value.Obj(value.Obj(value.Obj(state["go_ci_repairs"])["rounds"])[value.String(first["key"])])
		delete(row, "diagnosis_guidance")
		delete(row, "commit_assessment_output")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	delete(first, "diagnosis_guidance")
	delete(first, "commit_assessment_output")
	legacy, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil || !value.Equal(first, legacy) || legacy["diagnosis_output"] != tasks.StructuredCIRepairDiagnosisVersion {
		t.Fatal("resume rebound the legacy typed round", legacy, err)
	}
	for _, change := range []value.Map{{"head": "two", "workflows": snapshot["workflows"]}, {"head": "one", "workflows": []any{value.Map{"run_id": 11, "attempt": 2}}}} {
		if _, err = r.ciRepairRecord(ctx, request, change); err == nil || !strings.Contains(err.Error(), "exhausted") {
			t.Fatal("new head/attempt bypassed retained limit", err)
		}
	}
}

func TestCIRepairRetainedUnpinnedCodexDiagnosisStaysLegacy(t *testing.T) {
	t.Parallel()
	r, _, request := integrationRuntime(t)
	r.Engine.Worker = &ManagedWorker{Worker: &SDKWorker{Provider: agents.Codex}}
	var err error
	r.Effects, err = tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	pending := false
	request = integrationCIRound(t, r, request, &pending)
	ctx := context.WithValue(context.Background(), suggestionPolicyKey{}, suggestionPolicy{Owner: "dk-workflows:dk-pr-fix", Options: value.Map{"limits": value.Map{"review_cycles": 1}}})
	snapshot := value.Map{"head": "one", "workflows": []any{value.Map{"run_id": 11, "attempt": 1}}}
	key := ciRepairKey(r.PR, snapshot)
	legacy := value.Map{"task": request.development.ID + "/ci-repair/" + key, "head": snapshot["head"], "workflows": snapshot["workflows"], "phase": "reserved"}
	if err = request.development.Control.PolicyControl(ctx, func(state value.Map) error {
		state["go_ci_repairs"] = value.Map{"version": 1, "limit": 1, "rounds": value.Map{key: legacy}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy["key"] = key
	record, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil || !value.Equal(record, legacy) {
		t.Fatal("continuation rebound the legacy Codex diagnosis", record, err)
	}
}

func TestCIRerunUsesActualAttemptAndWaitsWithoutEditing(t *testing.T) {
	t.Parallel()
	testCIRerun(t, false)
}

func TestCIRerunRejectsChangedEvidence(t *testing.T) {
	t.Parallel()
	testCIRerun(t, true)
}

func testCIRerun(t *testing.T, drift bool) {
	reads := 0
	x := newCIRepairFixture(t, "rerun")
	attempt, sends := 1, 0
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, attempt, false)
		if attempt == 2 {
			value.Obj(checks[0])["conclusion"] = "success"
			value.Obj(jobs[0])["conclusion"] = "success"
			value.Obj(runs[0])["conclusion"] = "success"
		}
		return checks, runs, jobs
	}
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		a.read = func(_ context.Context, path string, limit int) ([]byte, bool, error) {
			reads++
			if drift && reads > 1 {
				return []byte("TestRegression failed"), false, nil
			}
			return []byte("Runner disconnected before checkout"), false, nil
		}
		base := a.call
		a.call = func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if path == "repos/o/r/actions/runs/11/rerun-failed-jobs" && method == "POST" {
				sends++
				attempt++
				return nil, nil
			}
			if path == "repos/o/r/actions/runs/11" && method == "GET" {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				return value.Map{"id": 11, "head_sha": head, "run_attempt": attempt, "status": "completed"}, err
			}
			return base(ctx, method, path, body)
		}
		r.API = a
		return nil
	}
	status, err := x.f.run(nil)
	if drift {
		if reads < 2 || sends != 0 || !strings.Contains(fmt.Sprint(status, err), "infrastructure rerun evidence changed") {
			t.Fatal(reads, sends, status, err)
		}
		return
	}
	if err != nil || iterationReport(status)["iteration_complete"] != true || attempt != 2 || sends != 1 {
		t.Fatal(status, err, attempt, sends)
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !os.IsNotExist(err) {
		t.Fatal("rerun edited source", err)
	}
	found := false
	for _, operation := range repairOperations(t, x) {
		if value.Obj(operation["request"])["kind"] == "ci-rerun" {
			found = true
		}
		if value.Obj(operation["request"])["kind"] == "ci-rerun" {
			receipt := value.Obj(operation["receipt"])
			if !value.Equal(receipt["attempt"], 2) || receipt["head"] != value.Obj(x.created["head"])["sha"] {
				t.Fatal("rerun receipt did not identify actual exact-head attempt", operation)
			}
		}
	}
	if !found {
		t.Fatal("rerun receipt missing")
	}
}
func TestCIRemoteFormattingUsesManagedEffectsAndNewHeadCI(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"format", "mixed", "missing-format"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			testCIRemoteFormatting(t, mode)
		})
	}
}

func testCIRemoteFormatting(t *testing.T, mode string) {
	t.Helper()
	x := newCIRepairFixture(t, "format")
	before := "package first\nfunc Value()int{return 1}\n"
	after := "package first\n\nfunc Value() int { return 1 }\n"
	x.f.implementationEffects = []fileEffect{{Kind: "add", Path: "first.go", Content: before, Mode: 0644}}
	effect := fileEffect{Kind: "modify", Path: "first.go", Expected: value.Hash([]byte(before)), ExpectedMode: 0644, Content: after, Mode: 0644}
	x.f.iterationEffects = []fileEffect{effect}
	if mode != "format" {
		next := effect
		next.Expected = value.Hash([]byte(after))
		after = strings.Replace(after, "return 1", "return 2", 1)
		next.Content = after
		x.f.iterationEffects = append(x.f.iterationEffects, next)
		if mode == "missing-format" {
			next.Expected = effect.Expected
			x.f.iterationEffects = []fileEffect{next}
		}
		report := x.f.semanticReport
		x.f.semanticReport = func(id string, original value.Map) value.Map {
			result := report(id, original)
			if strings.HasSuffix(id, "/diagnosis") {
				second := value.Merge(value.Obj(value.List(result["diagnoses"])[0]), value.Map{"name": "sibling", "kind": "code", "references": []any{"repos/o/r/actions/jobs/101/logs"}})
				result["diagnoses"] = append(value.List(result["diagnoses"]), second)
			}
			return result
		}
	}
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, 1, false)
		if raw, err := tasks.Git(context.Background(), x.remote, "show", head+":first.go"); err == nil && string(raw) == after {
			value.Obj(checks[0])["conclusion"] = "success"
			value.Obj(jobs[0])["conclusion"] = "success"
			value.Obj(runs[0])["conclusion"] = "success"
		}
		if mode != "format" {
			value.Obj(checks[1])["conclusion"] = value.Obj(checks[0])["conclusion"]
			value.Obj(jobs[1])["conclusion"] = value.Obj(jobs[0])["conclusion"]
		}
		return checks, runs, jobs
	}
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		base, read := a.call, a.read
		a.call = func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if path == "repos/o/r/actions/jobs/101" {
				first, err := base(ctx, method, "repos/o/r/actions/jobs/100", body)
				return value.Merge(value.Obj(first), value.Map{"id": 101, "name": "sibling"}), err
			}
			if strings.Contains(path, "/artifacts?") {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				return value.Map{"total_count": 1, "artifacts": []any{value.Map{"id": 77, "name": "dk-format-patch", "size_in_bytes": 1000, "expired": false, "workflow_run": value.Map{"head_sha": head}}}}, err
			}
			return base(ctx, method, path, body)
		}
		a.read = func(ctx context.Context, path string, limit int) ([]byte, bool, error) {
			if strings.HasSuffix(path, "/77/zip") {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return nil, false, err
				}
				tree, err := gitstate.Resolve(ctx, x.remote, head, "tree")
				if err != nil {
					return nil, false, err
				}
				return zippedFormat(t, remoteFormatPatch{Version: 1, Head: head, Tree: tree, Effects: []fileEffect{effect}}), false, nil
			}
			return read(ctx, path, limit)
		}
		r.API = a
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tasks.Git(context.Background(), x.remote, "show", head+":first.go")
	if mode == "missing-format" {
		if err != nil || string(raw) != before || len(repairOperations(t, x)) != 0 || iterationReport(status)["iteration_complete"] != false {
			t.Fatal("unproven replacement was published", err, status)
		}
		return
	}
	if err != nil || string(raw) != after {
		t.Fatal("remote formatter patch was not published", string(raw), err, status)
	}
	rows, err := x.f.last.Effects.SourceEdits("")
	if err != nil || len(rows) != len(x.f.iterationEffects) || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal("format patch lacks owned managed effect", rows, err, status)
	}
}

func repairOperations(t *testing.T, x *initialFixture) []value.Map {
	t.Helper()
	journal, err := publication.New(x.f.loc, x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := journal.Operations(x.f.last.PR)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestCIRepairDevelopmentBudgetSurvivesReopenAndNewFailedHead(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	own := value.Obj(value.Obj(x.f.iterationOptions["routes"])["own_pr"])
	value.Obj(own["options"])["limits"] = value.Map{"review_cycles": 1}
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 1, false) }
	status, err := x.f.run(nil)
	if err != nil || !strings.Contains(fmt.Sprint(status), "budget exhausted") {
		t.Fatal("new failed head did not consume original development ceiling", status, err)
	}
	before := value.Clone(x.f.calls)
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	var reservation value.Map
	if err = control.InspectPolicies(context.Background(), func(m value.Map) error {
		reservation = value.Obj(value.Clone(m["go_ci_repairs"]))
		if len(value.Obj(reservation["rounds"])) != 1 {
			return errors.New("missing consumed original repair reservation")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || !strings.Contains(fmt.Sprint(status), "budget exhausted") {
		t.Fatal("reopen reset exhausted repair budget", status, err)
	}
	for id, count := range value.Obj(before) {
		if strings.Contains(id, "/ci-repair/") && x.f.calls[id] != value.Int(count) {
			t.Fatal("reopen repeated completed repair sibling", before, x.f.calls)
		}
	}
	if err = control.InspectPolicies(context.Background(), func(m value.Map) error {
		if !value.Equal(reservation, m["go_ci_repairs"]) {
			return errors.New("reopen changed original consumed repair/native references")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCIRepairPendingPushReconcilesWithoutRepeatingRepair(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	unavailable := true
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		base := a.call
		a.call = func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if unavailable && path == "repos/o/r/pulls/9" {
				_, err := tasks.Git(ctx, x.remote, "show", "refs/heads/dk-workflows/"+x.f.id+":repair.go")
				if err == nil {
					return nil, errors.New("readback unavailable after repair push")
				}
			}
			return base(ctx, method, path, body)
		}
		r.API = a
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != false {
		t.Fatal(status, err)
	}
	operations := repairOperations(t, x)
	if len(operations) != 1 || operations[0]["status"] != "pending" {
		t.Fatal("lost readback did not retain pending send", operations)
	}
	original := value.Clone(operations[0]["response"])
	calls := value.Clone(x.f.calls)
	unavailable = false
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status, err)
	}
	operations = repairOperations(t, x)
	if len(operations) != 1 || operations[0]["status"] != "verified" || !value.Equal(original, operations[0]["response"]) {
		t.Fatal("recovery resent or lost original push", operations)
	}
	for id, count := range value.Obj(calls) {
		if strings.Contains(id, "/ci-repair/") && x.f.calls[id] != value.Int(count) {
			t.Fatal("reconciliation repeated paid repair", calls, x.f.calls)
		}
	}
}

func TestCIRepairResumesCommitPreparationFromSelectedFinalizer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		unavailable string
	}{
		{name: "same failed head and attempt"},
		{name: "new attempt while repair is unpublished", unavailable: "new attempt"},
		{name: "green check while repair is unpublished", unavailable: "success"},
		{name: "ambiguous retained implemented rounds", unavailable: "ambiguity"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			x := newCIRepairFixture(t, "code")
			var commit, implementation, diagnosis string
			x.f.nativeResponse = func(id string, req agents.Request, raw []byte) (agents.Response, error) {
				if strings.Contains(id, "/ci-repair/") {
					switch {
					case strings.HasSuffix(id, "/diagnosis"):
						diagnosis = id
					case strings.HasSuffix(id, "/implementation"):
						implementation = id
					case strings.HasSuffix(id, "/commit-preparation"):
						commit = id
						if x.f.calls[id] == 1 {
							return agents.Response{Text: "I reviewed the source.\n" + string(raw)}, nil
						}
					}
				}
				response := agents.Response{Text: string(raw)}
				if req.Agent.OutputSchema != nil {
					response.Structured = raw
				}
				return response, nil
			}
			status, err := x.f.run(nil)
			if err != nil || iterationReport(status)["iteration_complete"] != false || x.f.calls[commit] != 1 || x.f.calls[implementation] != 1 || x.f.calls[diagnosis] != 1 {
				t.Fatalf("expected one diagnosis, implementation, and blocked commit review: %v, %v", x.f.calls, err)
			}
			if ops := repairOperations(t, x); len(ops) != 0 {
				t.Fatalf("invalid report still planned publication: %v", ops)
			}
			ctx := context.Background()
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			roundKey := strings.TrimSuffix(strings.TrimPrefix(commit, x.f.id+"/ci-repair/"), "/commit-preparation")
			readRounds := func() value.Map {
				t.Helper()
				var rounds value.Map
				err := control.InspectPolicies(ctx, func(m value.Map) error {
					rounds = value.Obj(value.Clone(value.Obj(m["go_ci_repairs"])["rounds"]))
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				return rounds
			}
			before := readRounds()
			original := value.Obj(before[roundKey])
			if len(before) != 1 || original["phase"] != "implemented" || value.Obj(original["implementation"]) == nil {
				t.Fatal("failed commit review did not retain the accepted original repair round", before)
			}
			switch test.unavailable {
			case "new attempt":
				x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 2, false) }
			case "success":
				x.ci = func(head string) ([]any, []any, []any) {
					checks, runs, jobs := fixtureRound(head, 1, false)
					for _, rows := range [][]any{checks, runs, jobs} {
						value.Obj(rows[0])["conclusion"] = "success"
					}
					return checks, runs, jobs
				}
			case "ambiguity":
				// Even when the observed attempt still matches the original,
				// an ambiguous private record must not select a repair.
				other := value.Obj(value.Clone(original))
				value.Obj(value.List(other["workflows"])[0])["attempt"] = 2
				key := ciRepairKey(x.f.last.PR, other)
				other["task"] = x.f.id + "/ci-repair/" + key
				if err := control.PolicyControl(ctx, func(m value.Map) error {
					value.Obj(value.Obj(m["go_ci_repairs"])["rounds"])[key] = other
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				before = readRounds()
			}
			status, err = x.f.run(&tasks.Continuation{Retry: true})
			if err != nil || x.f.calls[implementation] != 1 || x.f.calls[diagnosis] != 1 {
				t.Fatalf("continuation repeated repair work: %v, %v", x.f.calls, err)
			}
			ops := repairOperations(t, x)
			after := readRounds()
			if test.unavailable != "" {
				if iterationReport(status)["iteration_complete"] != false || x.f.calls[commit] != 1 || len(ops) != 0 || !value.Equal(before, after) || x.creates != 1 {
					t.Fatal("unavailable original round authorized another task or publication", x.f.calls, ops)
				}
				for id, count := range x.f.calls {
					if count > 0 && strings.Contains(id, "/ci-repair/") && id != commit && id != implementation && id != diagnosis {
						t.Fatal("different attempt started a new paid repair", id)
					}
				}
				return
			}
			if iterationReport(status)["iteration_complete"] != true || x.f.calls[commit] != 2 || len(ops) != 1 || ops[0]["status"] != "verified" || x.creates != 1 {
				t.Fatalf("original commit review did not recover to one verified repair push: calls %v, operations %v, status %v", x.f.calls, ops, iterationReport(status))
			}
			published := value.Obj(after[roundKey])
			if len(after) != 1 || !value.Equal(published["implementation"], original["implementation"]) ||
				!value.Equal(published["workflows"], original["workflows"]) || published["head"] != original["head"] {
				t.Fatal("repair completion replaced the original attempt or its implementation receipt")
			}
		})
	}
}

func TestCIRepairPublishesSupportedLargeSource(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	content := "package first\n//" + strings.Repeat("x", (1<<20)+1) + "\n"
	x.f.iterationEffects[0].Content = content
	status, err := x.f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	data, err := tasks.Git(context.Background(), x.remote, "show", head+":repair.go")
	if err != nil || string(data) != content {
		t.Fatal("supported managed source was not pushed", len(data), err, status)
	}
	operations := repairOperations(t, x)
	if len(operations) != 1 || operations[0]["status"] != "verified" {
		t.Fatal("large-source repair publication did not verify", operations, status)
	}
}

const ignoredFormatArtifactRef = "repos/o/r/actions/artifacts/77/zip"

func offerMalformedFormatArtifact(t *testing.T, x *initialFixture) {
	t.Helper()
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		base, read := a.call, a.read
		a.call = func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if strings.Contains(path, "/artifacts?") {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				return value.Map{"total_count": 1, "artifacts": []any{value.Map{"id": 77, "name": "dk-format-patch", "expired": false, "size_in_bytes": 0, "workflow_run": value.Map{"head_sha": head}}}}, err
			}
			return base(ctx, method, path, body)
		}
		a.read = func(ctx context.Context, path string, limit int) ([]byte, bool, error) {
			if path == ignoredFormatArtifactRef {
				t.Error("code repair requested the unrelated formatter artifact")
				return nil, false, errors.New("syntax error produced no formatting payload")
			}
			return read(ctx, path, limit)
		}
		r.API = a
		return nil
	}
}

func TestCIRepairDistinctWorkflowsMayShareFailedJobName(t *testing.T) {
	t.Parallel()
	testDistinctCIWorkflows(t, "code")
}

func TestCIRerunMultipleWorkflows(t *testing.T) {
	t.Parallel()
	testDistinctCIWorkflows(t, "rerun")
}

func testDistinctCIWorkflows(t *testing.T, kind string) {
	x := newCIRepairFixture(t, kind)
	attempts := map[int]int{11: 1, 22: 1}
	var sends []int
	originalCI := x.ci
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := originalCI(head)
		if kind == "rerun" {
			checks, runs, jobs = fixtureRound(head, attempts[11], false)
		}
		check := value.Obj(value.Clone(checks[0]))
		job := value.Obj(value.Clone(jobs[0]))
		run := value.Obj(value.Clone(runs[0]))
		if kind == "rerun" {
			for _, v := range []any{checks[0], jobs[0], runs[0]} {
				if attempts[11] == 2 {
					value.Obj(v)["conclusion"] = "success"
				}
			}
			for _, v := range []value.Map{check, job, run} {
				v["conclusion"] = "failure"
				if attempts[22] == 2 {
					v["conclusion"] = "success"
				}
			}
			job["run_attempt"], run["run_attempt"] = attempts[22], attempts[22]
		}
		secondID := 200
		if kind == "rerun" {
			secondID = 300 + attempts[22]
		}
		check["id"] = secondID
		job["id"], job["run_id"], job["check_run_url"] = secondID, 22, fmt.Sprintf("https://api.github.com/repos/o/r/check-runs/%d", secondID)
		run["id"], run["workflow_id"] = 22, 8
		return append(checks, check), append(runs, run), append(jobs, job)
	}
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		if kind == "rerun" {
			a.read = func(context.Context, string, int) ([]byte, bool, error) {
				return []byte("Runner disconnected before checkout"), false, nil
			}
		}
		base := a.call
		a.call = func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if kind == "rerun" {
				for id, n := range attempts {
					url := fmt.Sprintf("repos/o/r/actions/runs/%d", id)
					if path == url+"/rerun-failed-jobs" && method == "POST" {
						sends = append(sends, id)
						attempts[id]++
						return nil, nil
					}
					if path == url && method == "GET" {
						head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
						return value.Map{"id": id, "head_sha": head, "run_attempt": n, "status": "completed"}, err
					}
				}
			}
			if strings.Contains(path, "/jobs?") {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return nil, err
				}
				_, _, jobs := x.ci(head)
				selected := []any{}
				for _, raw := range jobs {
					job := value.Obj(raw)
					if strings.Contains(path, fmt.Sprintf("/runs/%d/jobs?", value.Int(job["run_id"]))) {
						selected = append(selected, job)
					}
				}
				return value.Map{"total_count": len(selected), "jobs": selected}, nil
			}
			if path == "repos/o/r/actions/jobs/301" {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				return value.Map{"id": 301, "run_id": 22, "run_attempt": 1, "head_sha": head, "name": "failed", "status": "completed", "conclusion": "failure"}, err
			}
			if path == "repos/o/r/actions/jobs/200" {
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				return value.Map{"id": 200, "run_id": 22, "run_attempt": 1, "head_sha": head, "name": "failed", "status": "completed", "conclusion": "failure"}, err
			}
			return base(ctx, method, path, body)
		}
		r.API = a
		return nil
	}
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if strings.HasSuffix(id, "/diagnosis") {
			evidence := value.Obj(value.Obj(x.f.observed[id]["inputs"])["ci_failure_evidence"])
			rows := []any{}
			for _, raw := range value.List(evidence["failures"]) {
				f := value.Obj(raw)
				if kind == "rerun" {
					rows = append(rows, value.Map{"name": f["name"], "kind": kind, "reason": "The runner disconnected before fetching any PR changes.", "named_failures": []any{"checkout"}, "references": []any{f["log_ref"]}})
					continue
				}
				rows = append(rows, value.Map{"name": f["name"], "kind": "code", "reason": "The distinct job log names TestRegression.", "named_failures": []any{"TestRegression"}, "references": []any{f["log_ref"]}})
			}
			report["diagnoses"] = rows
		}
		return report
	}
	status, err := x.f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	operations := repairOperations(t, x)
	if kind == "rerun" {
		if !value.Equal(sends, []int{11, 22}) || len(operations) != 2 || iterationReport(status)["iteration_complete"] != true {
			t.Fatal(sends, len(operations), status)
		}
		for _, op := range operations {
			if op["status"] != "verified" || !value.Equal(value.Obj(op["receipt"])["attempt"], 2) {
				t.Fatal(op)
			}
		}
		return
	}
	if len(operations) != 1 || operations[0]["status"] != "verified" {
		t.Fatal("equal job names blocked multi-workflow repair", operations, status)
	}
}

func externalRepairPush(ctx context.Context, directory string, x *initialFixture) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	branch := "dk-workflows/" + x.f.id
	if _, err := tasks.Git(ctx, directory, "clone", "--quiet", "--branch", branch, x.remote, "."); err != nil {
		return "", fmt.Errorf("external fixture clone: %w", err)
	}
	if err := os.WriteFile(filepath.Join(directory, "external.txt"), []byte("compatible external change\n"), 0644); err != nil {
		return "", err
	}
	for _, args := range [][]string{{"add", "external.txt"}, {"-c", "user.name=External", "-c", "user.email=external@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Compatible external push"}, {"push", "--quiet", "origin", branch}} {
		if _, err := tasks.Git(ctx, directory, args...); err != nil {
			return "", err
		}
	}
	return gitstate.Resolve(ctx, directory, "HEAD", "commit")
}

func TestCIRepairReconcilesCompatiblePushBeforeReadback(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	external := ""
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	directory := t.TempDir()
	x.readMutation = func(value.Map) error {
		if external == "" {
			if _, err := tasks.Git(context.Background(), x.remote, "show", "refs/heads/dk-workflows/"+x.f.id+":repair.go"); err == nil {
				var err error
				external, err = externalRepairPush(ctx, directory, x)
				return err
			}
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || external == "" {
		t.Fatal(status, err, external)
	}
	operations := repairOperations(t, x)
	for _, operation := range operations {
		if operation["status"] == "pending" {
			status, err = x.f.run(&tasks.Continuation{Retry: true})
			if err != nil {
				t.Fatal(status, err)
			}
			operations = repairOperations(t, x)
			break
		}
	}
	found := false
	for _, operation := range operations {
		if value.Obj(operation["request"])["kind"] == "ci-repair-push" {
			found = operation["status"] == "verified" && value.Obj(operation["receipt"])["remote_head"] == external
		}
	}
	if !found {
		t.Fatal("compatible descendant did not reconcile original repair", operations, status)
	}
	if _, err = tasks.Git(context.Background(), x.f.last.Directory, "merge-base", "--is-ancestor", external, "HEAD"); err != nil {
		t.Fatal("compatible external push was not incorporated", err, status)
	}
}

func TestCIRepairNativeLeaseRejectionRecoversWithoutResend(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	external := ""
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	directory := t.TempDir()
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		r.integrationFault = func(phase string) error {
			if phase == "before-ci-repair-push" && external == "" {
				var err error
				external, err = externalRepairPush(ctx, directory, x)
				return err
			}
			return nil
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || external == "" || iterationReport(status)["iteration_complete"] != false {
		t.Fatal(status, err, external)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(status, err)
	}
	found := false
	for _, operation := range repairOperations(t, x) {
		if value.Obj(operation["request"])["kind"] == "ci-repair-push" {
			found = operation["status"] == "not_applied" && value.Obj(operation["receipt"])["remote_head"] == external
		}
	}
	if !found {
		t.Fatal("authoritative rejection was not reconciled", status)
	}
	for id, count := range value.Obj(calls) {
		if strings.Contains(id, "/ci-repair/") && x.f.calls[id] != value.Int(count) {
			t.Fatal("recovery repeated original semantic repair", calls, x.f.calls)
		}
	}
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(context.Background(), x.remote, "merge-base", "--is-ancestor", external, head); err != nil {
		t.Fatal("recovery lost external ancestry", status, err)
	}
	if _, err = tasks.Git(context.Background(), x.remote, "show", head+":repair.go"); err != nil {
		t.Fatal("recovery did not publish integrated repair", status, err)
	}
}

func TestCIRepairCallbackGitFailureRetiresManagedJob(t *testing.T) {
	t.Parallel()
	x := newCIRepairFixture(t, "code")
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		r.integrationFault = func(phase string) error {
			if phase == "before-ci-repair-push" {
				called = true
				_, err := externalRepairPush(ctx, directory, x)
				return err
			}
			return nil
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || !called || status["state"] != "blocked" || !strings.Contains(fmt.Sprint(status), "external fixture clone") {
		t.Fatal("callback error did not retire and record the managed job", status, err, called)
	}
}

func TestCIRepairResumesPreparedPush(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"after-ci-repair-preparation", "before-ci-repair-push"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			testCIRepairResumesPush(t, stop)
		})
	}
}

func testCIRepairResumesPush(t *testing.T, stop string) {
	t.Helper()
	x := newCIRepairFixture(t, "code")
	blocked := true
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil || r.PR == "" {
			return err
		}
		r.integrationFault = func(phase string) error {
			if blocked && phase == stop {
				return errors.New("interrupted before CI repair dispatch")
			}
			return nil
		}
		return nil
	}
	status, err := x.f.run(nil)
	ops := repairOperations(t, x)
	if err != nil || iterationReport(status)["iteration_complete"] != false || len(ops) != 1 || !unsentRepair(ops[0]) {
		t.Fatal("missing unsent repair", ops, err)
	}
	if stop == "before-ci-repair-push" {
		// The pin can change between initial recovery checks and preparation.
		approved := value.Obj(value.Obj(ops[0]["request"])["approved"])
		plan := gitstate.CommitPlan{ID: value.String(approved["plan"])}
		plan.After.Head = value.String(approved["commit"])
		record := value.Map{"task": approved["task"], "operation": ops[0]["operation"]}
		moved := github.LifecyclePin{Pull: github.Pull{Head: "changed"}}
		err := x.f.last.publishRepair(context.Background(), Request{}, moved, plan, record, "ci-repair-push", func(context.Context, Request, value.Map, value.Map) error {
			return errors.New("unexpected preparation")
		})
		if err == nil || !strings.Contains(err.Error(), "lifecycle changed") || len(repairOperations(t, x)) != 1 {
			t.Fatal("reprepared against a different remote", err)
		}
	}
	calls := value.Clone(x.f.calls)
	blocked = false
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	after := repairOperations(t, x)
	if stop == "before-ci-repair-push" {
		if ops[0]["status"] != "not_applied" || ops[0]["pre_dispatch_stop"] == nil || len(after) != 2 {
			t.Fatal(ops, after)
		}
		for _, op := range after {
			if op["operation_id"] != ops[0]["operation_id"] {
				if op["status"] != "verified" || op["request_hash"] != ops[0]["request_hash"] || err != nil || iterationReport(status)["iteration_complete"] != true {
					t.Fatal("failed fresh preparation", op, err)
				}
			}
		}
	} else if err != nil || iterationReport(status)["iteration_complete"] != true || len(after) != 1 || after[0]["operation_id"] != ops[0]["operation_id"] || after[0]["status"] != "verified" {
		t.Fatal("original repair did not resume", iterationReport(status), after, err)
	}
	for id, count := range value.Obj(calls) {
		if strings.Contains(id, "/ci-repair/") && x.f.calls[id] != value.Int(count) {
			t.Fatal("repeated repair work", id, count, x.f.calls[id])
		}
	}
}

func TestNextCIRerun(t *testing.T) {
	t.Parallel()
	failed := func(run, attempt int) value.Map {
		return value.Map{"bucket": "fail", "run_id": run, "attempt": attempt}
	}
	for _, checks := range [][]any{nil, {failed(0, 1)}, {failed(1, 0)}, {failed(2, 1), failed(2, 2)}, {failed(2, 1), failed(0, 1)}} {
		if _, _, err := nextCIRerun(value.Map{"checks": checks}); err == nil {
			t.Fatal(checks)
		}
	}
	for _, checks := range [][]any{{failed(5, 1), failed(2, 1), failed(2, 1)}, {failed(1, 2), failed(2, 1), value.Map{"bucket": "pass"}}} {
		if run, n, err := nextCIRerun(value.Map{"checks": checks}); err != nil || run != 2 || n != 1 {
			t.Fatal(checks, run, n, err)
		}
	}
}
