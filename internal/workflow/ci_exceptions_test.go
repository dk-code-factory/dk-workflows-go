package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestLiveCIExceptions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pipeline", "test", "wrong signature", "different job", "missing logs", "stale attempt", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, _, pull, snapshot, _, archives := newFlakeProofFixture(t)
			// Keep the GitHub evidence, with no known-flake knowledge to waive it.
			r.Locations = storage.Locations{Home: t.TempDir()}
			r.Engine.Config = config.Loader{Locations: r.Locations}
			entry := value.Map{"kind": "test", "workflow": knownFlakeWorkflow, "job": "failed", "test": knownFlakeTest, "signature": value.MustDigest([]string{knownFlakeOutput}), "reason": "Temporary waiver"}
			switch mode {
			case "pipeline":
				entry["kind"], entry["test"], entry["signature"] = "pipeline", nil, nil
				clear(archives)
			case "wrong signature":
				entry["signature"] = "different"
			case "different job":
				entry["job"] = "unrelated"
			case "missing logs":
				clear(archives)
			case "stale attempt":
				value.Obj(value.List(snapshot["checks"])[0])["attempt"] = 2
			case "incomplete":
				snapshot["checks"] = append(value.List(snapshot["checks"]), value.Map{"bucket": "pending"})
			}
			admission, err := r.Engine.Config.PrepareBatch("exception", "Accept exception", r.Repository, "", []any{value.Map{"domain": "ci-exceptions", "scope": "repo", "action": "add", "value": entry}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Engine.Config.Admit(t.Context(), admission); err != nil {
				t.Fatal(err)
			}
			result, err := r.verifyRoundFlakes(t.Context(), pull, snapshot)
			if mode == "different job" && err == nil && result == nil {
				return
			}
			if mode != "pipeline" && mode != "test" {
				if err == nil && result["result"] != "failure" {
					t.Fatal(result, err)
				}
				return
			}
			if err != nil || result["result"] != "accepted_exceptions" || result["raw_result"] != "failure" || result["flake_rerun_proof"] != nil || len(value.List(result["ignored_failures"])) != 1 {
				t.Fatal(result, err)
			}
			item := value.Obj(value.List(result["ignored_failures"])[0])
			proof := value.Obj(value.List(item["exceptions"])[0])
			if proof["reason"] != entry["reason"] || proof["scope"] != "repo" || !value.Text(proof["fingerprint"]) || value.Int(item["attempt"]) != 1 {
				t.Fatal(item)
			}
		})
	}
}

func TestCIActionLimits(t *testing.T) {
	t.Parallel()
	r, _, request := integrationRuntime(t)
	var err error
	r.Effects, err = tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	pending := false
	request = integrationCIRound(t, r, request, &pending)
	owner := func(limit int) context.Context {
		return context.WithValue(t.Context(), suggestionPolicyKey{}, suggestionPolicy{Owner: "dk-workflows:dk-pr-fix", Options: value.Map{"limits": value.Map{"ci_reruns_per_head": limit, "ci_repairs_per_cycle": 0}}})
	}
	round := func(head string, attempt, limit int) value.Map {
		row, err := r.ciRepairRecord(owner(limit), request, value.Map{"head": head, "workflows": []any{value.Map{"run_id": 11, "attempt": attempt}}})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	first := round("one", 1, 1)
	for range 2 {
		if err := reserveCIAction(owner(1), request, first, "rerun"); err != nil {
			t.Fatal(err)
		}
	}
	next := round("one", 2, 3)
	for _, action := range []string{"rerun", "repair"} {
		if err := reserveCIAction(owner(3), request, next, action); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
			t.Fatal(action, err)
		}
	}
	if err := reserveCIAction(owner(3), request, round("two", 1, 3), "rerun"); err != nil {
		t.Fatal(err)
	}
}

func TestCIDiagnosisRequiresExactReferences(t *testing.T) {
	t.Parallel()
	failure := value.Map{"name": "job", "log_ref": "log", "check": value.Map{"run_id": 1, "attempt": 2}}
	artifact := value.Map{"ref": "artifact", "head": "head", "run_id": 1, "attempt": 2, "expired": false}
	evidence := value.Map{"failures": []any{failure}, "artifacts": []any{artifact}, "head": "head"}
	row := value.Map{"kind": "rerun", "name": "job", "reason": "Runner disconnected before checkout", "named_failures": []any{"checkout"}, "references": []any{"log", "artifact"}}
	report := value.Map{"diagnoses": []any{row}}
	if ok, err := diagnosisKinds(report, evidence); err != nil || !ok {
		t.Fatal(err)
	}
	artifact["attempt"] = 1
	if _, err := diagnosisKinds(report, evidence); err == nil {
		t.Fatal("stale artifact")
	}
	row["references"] = []any{"log", "invented"}
	if _, err := diagnosisKinds(report, evidence); err == nil {
		t.Fatal("unknown reference")
	}
	row["references"] = []any{"log"}
	row["named_failures"] = []any{nil}
	if _, err := diagnosisKinds(report, evidence); err == nil {
		t.Fatal("missing failure")
	}
	if _, err := diagnosisKinds(value.Map{"diagnoses": []any{}}, value.Map{}); err == nil {
		t.Fatal("empty report")
	}
}

func TestCombinedCIExceptions(t *testing.T) {
	t.Parallel()
	r, _, pull, snapshot, responses, archives := newFlakeProofFixture(t)
	ctx := t.Context()
	archives["repos/o/r/actions/runs/11/attempts/1/logs"] = makeFlakeArchive(t, "failed", "TestIntermittent", knownFlakeOutput, "fail", "TestAllowed", "TestRegistry")
	signature := value.MustDigest([]string{knownFlakeOutput})
	entry := value.Map{"kind": "test", "workflow": knownFlakeWorkflow, "job": "failed", "test": "fixture::TestAllowed", "signature": signature, "reason": "Temporary waiver"}
	admission, err := r.Engine.Config.PrepareBatch("mixed", "Waive only TestAllowed", r.Repository, "", []any{value.Map{"domain": "ci-exceptions", "scope": "repo", "action": "add", "value": entry}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Engine.Config.Admit(ctx, admission); err != nil {
		t.Fatal(err)
	}
	exceptions, err := r.Engine.Config.CIExceptions(r.Repository)
	if err != nil {
		t.Fatal(err)
	}
	issue := value.Map{"number": 43, "state": "open", "updated_at": "2026-12-01T00:00:00Z", "html_url": "https://github.com/o/r/issues/43", "title": "fixture::TestRegistry", "body": "Known flaky test: `" + knownFlakeWorkflow + "` `failed` `fixture::TestRegistry` `" + signature + "`"}
	responses["repos/o/r/issues/43"] = issue
	api := r.API.(repairEvidenceAPI)
	base := api.call
	searches, reads := 0, 0
	reset := false
	api.call = func(ctx context.Context, method, path string, params value.Map) (any, error) {
		if strings.HasPrefix(path, "search/issues?") {
			if !strings.Contains(path, "TestRegistry") {
				t.Fatal("searched covered failure", path)
			}
			searches++
			return value.Map{"items": []any{issue}, "total_count": 1}, nil
		}
		if path == "repos/o/r/issues/43" {
			reads++
			if reset {
				change, err := r.Engine.Config.PrepareBatch("reset", "Clear exceptions", r.Repository, "", []any{value.Map{"domain": "ci-exceptions", "scope": "repo", "action": "reset"}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = r.Engine.Config.Admit(ctx, change); err != nil {
					t.Fatal(err)
				}
			}
		}
		return base(ctx, method, path, params)
	}
	r.API = api
	classify := func() value.Map {
		got, err := r.classifyRound(ctx, pull, snapshot, exceptions, &Request{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := classify()
	if got["result"] != "accepted_exceptions" || got["raw_result"] != "failure" || got["flake_rerun_proof"] != nil || len(value.List(got["ignored_failures"])) != 3 || searches != 1 || reads != 1 {
		t.Fatal(searches, reads, got)
	}
	for _, row := range value.List(got["ignored_failures"]) {
		item := value.Obj(row)
		switch item["test"] {
		case knownFlakeTest:
			if !value.Equal(item["issues"], []string{"https://github.com/o/r/issues/42"}) {
				t.Fatal(item)
			}
		case "fixture::TestAllowed":
			if len(value.List(item["exceptions"])) != 1 {
				t.Fatal(item)
			}
		case "fixture::TestRegistry":
			if !value.Equal(item["issues"], []string{issue["html_url"].(string)}) {
				t.Fatal(item)
			}
		default:
			t.Fatal(item)
		}
	}
	if strict, err := r.verifyRoundFlakes(ctx, pull, snapshot); err != nil || strict["result"] != "failure" || reads != 1 {
		t.Fatal("registry authorized repair", strict, err)
	}
	issue["state"] = "closed"
	if got = classify(); got["result"] != "failure" || searches != 1 || reads != 2 {
		t.Fatal(got, searches, reads)
	}
	issue["state"] = "open"
	value.Obj(responses["repos/o/r/issues/42"])["state"] = "closed"
	if got = classify(); got["result"] != "failure" || reads != 2 {
		t.Fatal("overrode invalid managed proof", got, reads)
	}
	value.Obj(responses["repos/o/r/issues/42"])["state"] = "open"
	reset = true
	if got, err := r.classifyRound(ctx, pull, snapshot, exceptions, &Request{}); err == nil || !strings.Contains(err.Error(), "exceptions changed") || got != nil {
		t.Fatal("accepted changed exceptions", got, err)
	}
}
