package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func semanticKindFixture(t *testing.T, kinds []string, exclusion string) (*Runtime, Request) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "protected.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	rule := policyFixture(t, loc, "repo", "protected.go", false).Bindings[0].Policy
	rule.Scope.ChangeKinds = kinds
	if exclusion == "path" {
		rule.Scope.Paths = []decisions.Selector{{Kind: "file", Path: "excluded.go"}}
	}
	if exclusion == "kind" {
		rule.Scope.Semantic = "authentication behavior"
	}
	p, err := (policies.Resolver{Locations: loc, Repository: "repo", Directory: dir}).Admit(rule.Source.Quote, policies.Admission{Policies: []policies.Policy{rule}})
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	control := repairControl(t, loc, id, p)
	if err = control.Admit(context.Background(), "semantic-kind-fixture"); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Config: config.Loader{Locations: loc}, Repository: "repo", Lifecycle: control, PolicyDirectory: dir}
	return &Runtime{Engine: e, Locations: loc, Repository: "repo", Directory: dir}, Request{ID: id, Role: "implementation", DecisionPolicies: p, Inputs: value.Map{"worker_safe": true, "test_success": true}}
}

func semanticKindWorker(r *Runtime, status string, calls *int) {
	worker := assessmentWorker(r, nil, false)
	worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		*calls++
		if err := checkAssessmentCapabilities(native); err != nil {
			return agents.Response{}, err
		}
		payload, err := value.Object([]byte(native.Prompt))
		if err != nil {
			return agents.Response{}, err
		}
		inputs := value.Obj(payload["inputs"])
		raw, err := json.Marshal(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"independent exact kind review"}, "summary": "semantic kind review", "policy": inputs["policy_id"], "scope": inputs["scope"], "applicability": status, "reason": "Independent reviewer classified exact proposed content and kinds"})
		if err != nil {
			return agents.Response{}, err
		}
		return agents.Response{Text: completionFixtureJSON(string(raw))}, nil
	})
}

func TestSemanticKindsReachIndependentRuntimeAssessmentAndPermission(t *testing.T) {
	t.Parallel()
	for _, kinds := range [][]string{{"documentation"}, {"test"}, {"add", "documentation"}, {"modify", "documentation"}} {
		for _, status := range []string{"applicable", "not_applicable"} {
			t.Run(fmt.Sprint(kinds)+"/"+status, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				r, request := semanticKindFixture(t, kinds, "")
				calls := 0
				semanticKindWorker(r, status, &calls)
				tools, err := r.RepositoryToolsContext(ctx, true, request)
				if err != nil {
					t.Fatal(err)
				}
				write := validationTool(t, tools, "write_file")
				for i := 0; i < 2; i++ {
					assessment, e := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
					if e != nil {
						t.Fatal("semantic kind never reached attributable independent assignment", e)
					}
					if assessment.Task != request.ID || assessment.Assignment == request.ID || assessment.Reference["assignment"] != assessment.Assignment || assessment.Applicability != status {
						t.Fatal("lost independent assignment identity", assessment)
					}
					if _, e = tasks.ValidateNativeReceipt(ctx, r.Locations, assessment.Assignment, assessment.Reference); e != nil {
						t.Fatal(e)
					}
				}
				if calls != 1 {
					t.Fatal("cached semantic result allocated another native call", calls)
				}
				before, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
				if string(before) != "old" {
					t.Fatal("assessment released an edit")
				}
				_, err = write.Execute(ctx, actionWrite(t, "protected.go", "new"))
				needsPermit := status == "applicable" || kinds[0] == "modify"
				if needsPermit {
					if err == nil {
						t.Fatal("semantic/deterministic applicability granted human permission")
					}
					if permitActionQuestions(t, r) != 1 {
						t.Fatal("missing exact sourced action question")
					}
					if _, err = write.Execute(ctx, actionWrite(t, "protected.go", "new")); err != nil {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal("independent negative semantic result failed actual effect", err)
				}
				after, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
				if string(after) != "new" || calls != 1 {
					t.Fatal("actual managed effect or native allowance changed", string(after), calls)
				}
			})
		}
	}
}

func TestSemanticKindAssessmentPreservesExclusionsAndFreshness(t *testing.T) {
	t.Parallel()
	for _, exclusion := range []string{"path", "kind"} {
		t.Run("excluded/"+exclusion, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			kinds := []string{"documentation"}
			if exclusion == "kind" {
				kinds = []string{"add"}
			}
			r, request := semanticKindFixture(t, kinds, exclusion)
			calls := 0
			semanticKindWorker(r, "not_applicable", &calls)
			if _, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err == nil || calls != 0 {
				t.Fatal("deterministic exclusion erased before assignment", err, calls)
			}
			state, err := policies.Read(ctx, r.Engine.Lifecycle)
			if err != nil || len(state.Assessments) != 0 || len(state.Questions) != 0 {
				t.Fatal("excluded work acquired attributable evidence", state, err)
			}
		})
	}
	for _, damage := range []string{"source", "effect", "evidence"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, request := semanticKindFixture(t, []string{"documentation"}, "")
			calls := 0
			semanticKindWorker(r, "not_applicable", &calls)
			if _, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err != nil {
				t.Fatal(err)
			}
			action, err := writeDecisionAction(filepath.Join(r.Directory, "protected.go"), writeArguments{Path: "protected.go", Content: "new", Expected: value.Hash([]byte("old"))})
			if err != nil {
				t.Fatal(err)
			}
			before, err := storage.Read(filepath.Join(r.Engine.Lifecycle.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "source":
				err = os.WriteFile(filepath.Join(r.Directory, "protected.go"), []byte("drift"), 0600)
			case "effect":
				action.Changes[0].After = value.Hash([]byte("broader"))
			case "evidence":
				request.Inputs["worker_safe"] = false
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = r.CheckDecisionAction(ctx, request, action); err == nil {
				t.Fatal("old semantic result released changed actual evidence")
			}
			after, _ := storage.Read(filepath.Join(r.Engine.Lifecycle.Root, "control.json"))
			if !value.Equal(value.Obj(before["go_decision_policies"])["assessments"], value.Obj(after["go_decision_policies"])["assessments"]) || !value.Equal(before["tasks"], after["tasks"]) || calls != 1 {
				t.Fatal("drift repinned native evidence or reset allowance")
			}
		})
	}
}
