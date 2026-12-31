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
