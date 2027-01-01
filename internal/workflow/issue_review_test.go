package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIssueReviewRecovery(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	repo := "github.com/o/r"
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer","validation":{"mode":"ci_only","issue_repairs":0}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := (servicepolicy.Source{Path: path}).Admit(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	issue := value.Map{"state": "open", "title": "failure", "body": "", "id": 7, "number": 2, "html_url": "https://github.com/o/r/issues/2", "labels": []any{value.Map{"name": "bot:implement"}}}
	hash, err := servicepolicy.IssueSource(repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	gate, err = gate.ForIssue(issue, hash)
	if err != nil {
		t.Fatal(err)
	}
	ctx := gate.Bind(context.Background())
	r := Runtime{Locations: f.loc, Repository: repo, Engine: &Engine{Lifecycle: f.control}}
	parent := Request{ID: f.id, ValidationProfile: &config.ValidationProfile{BroadLocation: "local"}}
	results, failure, err := r.issueValidation(ctx, parent, f.id)
	if err != nil || failure != nil || !value.Text(results["ci"]) || len(results) != 1 {
		t.Fatal(results, failure, err)
	}
	receipt := func(assignment string, report value.Map) value.Map {
		raw, err := value.Canonical(report)
		if err != nil {
			t.Fatal(err)
		}
		id := tasks.ID()
		native := value.Map{"taskId": id, "text": string(raw), "cost": value.Map{"status": "completed"}}
		if err := tasks.SaveNativeReceipt(ctx, r.Locations, assignment, native); err != nil {
			t.Fatal(err)
		}
		ref, err := tasks.NativeReceiptReference(ctx, r.Locations, assignment, id, raw, native)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"assertion at x_test.go:4"}, "regression_tests": []any{"x_test.go"}}
	ref := receipt(f.id+"/implementation", report)
	review := receipt(f.id+"/issue-review", report)
	before := gitstate.WorkspaceSnapshot{Head: "pinned", Files: map[string]gitstate.FileState{"x_test.go": {Kind: "file"}}}
	row := value.Map{"id": f.id, "snapshot": value.MustDigest(before), "paths": []any{"x_test.go"}, "implementation": ref, "review": review, "findings": []any{"missing coverage"}, "validation": results, "outcome": Outcome{ID: f.id + "/implementation", Complete: true, NativeEvidence: ref}}
	save := func() {
		if err := f.control.PolicyControl(ctx, func(m value.Map) error { m[issueRounds] = []any{row}; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if _, err := r.executeIssueImplementation(ctx, parent, Request{}, nil, ""); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatal(err)
	}
	if _, err := r.acceptedIssueImplementation(ctx, f.id, ref, before); err == nil {
		t.Fatal("accepted pending findings")
	}
	row["findings"] = []any{}
	save()
	if out, err := r.executeIssueImplementation(ctx, parent, Request{}, nil, ""); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if id, err := r.acceptedIssueImplementation(ctx, f.id, ref, before); err != nil || id != f.id+"/implementation" {
		t.Fatal(id, err)
	}
	if _, err := r.acceptedIssueImplementation(ctx, f.id, review, before); err == nil {
		t.Fatal("accepted substituted implementation")
	}
	if _, err := r.acceptedIssueImplementation(ctx, f.id, ref, gitstate.WorkspaceSnapshot{}); err == nil {
		t.Fatal("accepted changed revision")
	}
	row["review"] = ref
	save()
	if _, err := r.acceptedIssueImplementation(ctx, f.id, ref, before); err == nil {
		t.Fatal("accepted self review")
	}
}

func TestIssueReviewRequiresRegression(t *testing.T) {
	t.Parallel()
	paths := []string{"regression_test.go"}
	report := value.Map{"complete": true, "evidence": []any{"case"}, "findings": []any{}}
	for _, tests := range []any{nil, []any{}, []any{"foreign.go"}, []any{""}, []any{" regression_test.go"}, []any{"regression_test.go", "regression_test.go"}} {
		report["regression_tests"] = tests
		if issueReviewReport(report, paths) == nil {
			t.Fatal(tests)
		}
	}
	report["regression_tests"] = []any{}
	report["findings"] = []any{"missing test"}
	if err := issueReviewReport(report, paths); err != nil {
		t.Fatal(err)
	}
}
