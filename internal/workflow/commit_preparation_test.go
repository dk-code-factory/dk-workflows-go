package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func saveCommitPolicy(t *testing.T, r *Runtime, rules gitstate.CommitRules) {
	t.Helper()
	path, e := r.Engine.Config.ScopePath(r.Repository)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(rules)
	if e = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-commit-split": value.Map{"options": value.Map{"policy": value.Map{"prompt": string(raw)}}}}}); e != nil {
		t.Fatal(e)
	}
}
func TestCommitControllerConfiguredGroupsAndAllOwnedKinds(t *testing.T) {
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.bound = true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{{Kind: "add", Path: "one", Content: "one\n", Mode: 0644}, {Kind: "add", Path: "two", Content: "two\n", Mode: 0644}}
	f.beforeDevelop = func(r *Runtime) {
		saveCommitPolicy(t, r, gitstate.CommitRules{MaxAddedLines: 1, MaxFiles: 1, MaxMessageLine: 80, SubjectPrefix: "fix: ", RequiredTrailers: []string{"Signed-off-by"}, Grouping: "one-per-path"})
	}
	f.commitReport = func(inputs value.Map) value.Map {
		groups := []any{}
		for _, path := range value.List(inputs["owned_changes"]) {
			groups = append(groups, value.Map{"paths": []any{path}, "message": "fix: accept " + value.String(path) + "\n\nSigned-off-by: Fixture <fixture@example.invalid>\n"})
		}
		return value.Map{"groups": groups}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "draft" {
		t.Fatal(status)
	}
	p, state, e := f.last.Workspace.ReconcileCommits(context.Background())
	if e != nil || state != "applied" || len(p.Commits) != 2 {
		t.Fatal(state, p, e)
	}
	series, e := gitstate.Series(context.Background(), f.last.Directory, p.Base, p.After.Head)
	if e != nil {
		t.Fatal(e)
	}
	for _, raw := range value.List(series["commits"]) {
		c := value.Obj(raw)
		if !strings.HasPrefix(value.String(c["message"]), "fix: ") || !strings.Contains(value.String(c["message"]), "Signed-off-by:") {
			t.Fatal(c)
		}
	}
	original, _ := f.last.Effects.Read()
	status, e = f.run(&tasks.Continuation{})
	if e != nil || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status, e)
	}
	after, _ := f.last.Effects.Read()
	if !value.Equal(original, after) || f.calls[f.id+"/commit-preparation"] != 1 {
		t.Fatal("native evidence/budgets changed on reopen")
	}
}
func TestCommitControllerSeparatelyAuthorizedRewriteActualGit(t *testing.T) {
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.bound = true
	f.requestText = "Implement https://github.com/o/r/issues/7. Ask before rewriting commit history."
	f.policy = &policies.Policy{ID: "history-rewrite", Source: policies.Source{Kind: "request", Quote: "Ask before rewriting commit history."}, Instruction: "Ask before rewriting commit history.", Scope: policies.Scope{Tasks: []string{"commit-preparation"}, Modes: []string{"implementation"}}, Interpretation: "structured"}
	var original string
	var originalTree string
	f.beforeDevelop = func(r *Runtime) {
		saveCommitPolicy(t, r, gitstate.CommitRules{MaxAddedLines: 1, MaxMessageLine: 80, RequiredTrailers: []string{"Signed-off-by"}, Grouping: "semantic"})
		if original != "" {
			return
		}
		ctx := context.Background()
		temp := t.TempDir()
		index := filepath.Join(temp, "index")
		run := func(input []byte, args ...string) string {
			raw, e := tasks.ControllerGit(ctx, r.Directory, index, input, args...)
			if e != nil {
				t.Fatal(e)
			}
			return strings.TrimSpace(string(raw))
		}
		run(nil, "read-tree", f.tip)
		blob := run([]byte("one\ntwo\n"), "hash-object", "-w", "--stdin")
		run([]byte("100644 "+blob+"\tsplit\x00"), "update-index", "-z", "--index-info")
		originalTree = run(nil, "write-tree")
		var e error
		original, e = tasks.ControllerCommitTree(ctx, r.Directory, originalTree, f.tip, "Original too large\n\nSigned-off-by: Original <original@example.invalid>\n", value.Map{"name": "Original Author", "email": "original@example.invalid", "date": "2026-12-15T00:00:00Z"})
		if e != nil {
			t.Fatal(e)
		}
		ip, e := r.Workspace.PlanIntegration(ctx, gitstate.IntegrationSource{Head: original, Target: f.tip, Evidence: value.Hash([]byte("observed external fixture"))})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = r.Workspace.ApplyIntegration(ctx, ip.ID, func(context.Context, gitstate.IntegrationPlan, string) error { return nil }, nil); e != nil {
			t.Fatal(e)
		}
	}
	f.commitReport = func(value.Map) value.Map {
		trailer := "\n\nSigned-off-by: Original <original@example.invalid>\n"
		return value.Map{"rewrite_groups": value.Clone([]gitstate.RewriteGroup{{Sources: []string{original}, Changes: []gitstate.RewriteChange{{Path: "split", Content: "one\n", Mode: 0644}}, Message: "Split one" + trailer}, {Sources: []string{original}, Changes: []gitstate.RewriteChange{{Path: "split", Content: "one\ntwo\n", Mode: 0644}}, Message: "Split two" + trailer}})}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 4; i++ {
		if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] == "draft" {
			break
		}
		if permitActionQuestions(t, f.last) == 0 {
			t.Fatal("no dedicated current rewrite question", status)
		}
		status, e = f.run(&tasks.Continuation{})
		if e != nil {
			t.Fatal(e)
		}
	}
	if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status)
	}
	p, state, e := f.last.Workspace.ReconcileCommits(context.Background())
	if e != nil || state != "applied" || len(p.Commits) != 2 || p.Tree != originalTree || p.RewriteSource == "" {
		t.Fatal(p, state, e)
	}
	final, e := gitstate.Series(context.Background(), f.last.Directory, p.Base, p.After.Head)
	if e != nil {
		t.Fatal(e)
	}
	for _, raw := range value.List(final["commits"]) {
		if value.Obj(value.Obj(raw)["author"])["email"] != "original@example.invalid" {
			t.Fatal("author lost")
		}
	}
	if f.calls[f.id+"/commit-preparation"] != 1 {
		t.Fatal("permission waiting repeated native work", f.calls)
	}
	if _, e = os.Stat(filepath.Join(f.last.Directory, "split")); e != nil {
		t.Fatal(e)
	}
}
func TestCommitControllerUnknownPolicyBlocks(t *testing.T) {
	r, _ := actionFixture(t, false)
	path, e := r.Engine.Config.ScopePath(r.Repository)
	if e != nil {
		t.Fatal(e)
	}
	if e = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-commit-split": value.Map{"options": value.Map{"policy": value.Map{"prompt": "unknown prose policy"}}}}}); e != nil {
		t.Fatal(e)
	}
	if _, _, e = r.commitSettings(); e == nil {
		t.Fatal("unknown policy silently disabled")
	}
}

func TestCommitControllerCurrentPermissionAndTargetChangesBlock(t *testing.T) {
	for _, movement := range []string{"permission", "api-unknown", "target"} {
		t.Run(movement, func(t *testing.T) {
			f := newIssueAlternativeFixture(t)
			f.implement = true
			f.bound = true
			f.policy = implementationUnrelatedPolicy()
			f.implementationEffects = []fileEffect{{Kind: "add", Path: "owned", Content: "accepted\n", Mode: 0644}}
			moved := false
			f.beforeDevelop = func(r *Runtime) {
				original := r.API
				r.API = issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
					if moved {
						if movement == "api-unknown" {
							return nil, fmt.Errorf("current API unknown")
						}
						if movement == "permission" && path == "repos/o/r" {
							return value.Map{"default_branch": "main", "permissions": value.Map{"push": false}}, nil
						}
						if movement == "target" && path == "repos/o/r/git/ref/heads/main" {
							return value.Map{"object": value.Map{"sha": strings.Repeat("f", 40)}}, nil
						}
					}
					return original.Call(ctx, method, path, body)
				})
			}
			f.commitReport = func(inputs value.Map) value.Map {
				moved = true
				return value.Map{"groups": []any{value.Map{"paths": inputs["owned_changes"], "message": "Commit accepted changes\n"}}}
			}
			status, e := f.run(nil)
			if e != nil {
				t.Fatal(e)
			}
			if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "commit-preparation" {
				t.Fatal(status)
			}
			actual, e := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit")
			if e != nil || actual != f.tip {
				t.Fatal("changed lifecycle permitted Git mutation", actual, e)
			}
		})
	}
}

func TestCommitIntermediateKindsKeepHumanGateBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := actionFixture(t, false)
	original := request.DecisionPolicies.Bindings[0].Policy
	original.Scope.ChangeKinds = []string{"delete"}
	p, e := r.policyResolver().Admit(original.Source.Quote, policies.Admission{Policies: []policies.Policy{original}})
	if e != nil {
		t.Fatal(e)
	}
	r.Engine.Lifecycle = repairControl(t, r.Locations, tasks.ID(), p)
	request.DecisionPolicies = p
	hash := value.Hash([]byte("old"))
	action := policies.Action{Boundary: "commit", Changes: []policies.Change{{Path: "protected.go", Kind: "modify", Before: hash, After: hash, BeforeMode: 0600, AfterMode: 0600}}, Steps: [][]policies.Change{{{Path: "protected.go", Kind: "delete", Before: hash, BeforeMode: 0600}}, {{Path: "protected.go", Kind: "add", After: hash, AfterMode: 0600}}}, Evidence: value.Hash([]byte("exact whole rewrite"))}
	if e = r.CheckDecisionAction(ctx, request, action); e == nil {
		t.Fatal("final tree equality bypassed intermediate deletion gate")
	}
	if permitActionQuestions(t, r) != 1 {
		t.Fatal("expected one exact compound action question")
	}
	if e = r.CheckDecisionAction(ctx, request, action); e != nil {
		t.Fatal(e)
	}
	action.Steps[1][0].After = value.Hash([]byte("changed intermediate bytes"))
	if e = r.CheckDecisionAction(ctx, request, action); e == nil {
		t.Fatal("changed intermediate plan reused old answer")
	}
}
