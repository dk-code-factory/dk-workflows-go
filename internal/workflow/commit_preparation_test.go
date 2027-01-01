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

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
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
	t.Parallel()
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
		return value.Map{"groups": groups, "rewrite_groups": []any{}}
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
	raw, e := tasks.ValidateNativeReceiptOutput(context.Background(), f.last.Locations, p.Task, p.Assessment)
	if e != nil {
		t.Fatal(e)
	}
	native, e := value.StructuredReport(string(raw))
	if e != nil || !value.Equal(native["rewrite_groups"], []any{}) || len(p.RewriteGroups) != 0 {
		t.Fatalf("ordinary commit plan lost the original empty array: %v", e)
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

func TestCommitControllerRejectsInvalidRewritePlaceholders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rewrite any
		group   string
		want    string
	}{
		{name: "missing ordinary plan", rewrite: []any{}, want: "empty rewrite proposal"},
		{name: "malformed", rewrite: value.Map{}, group: "one", want: "cannot unmarshal object"},
		{name: "null", group: "one", want: "empty rewrite proposal"},
		{name: "ordinary plan misses owned path", rewrite: []any{}, group: "unowned", want: "commit group has no accepted path effect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.implement = true
			f.bound = true
			f.policy = implementationUnrelatedPolicy()
			f.implementationEffects = []fileEffect{{Kind: "add", Path: "one", Content: "one\n", Mode: 0644}}
			f.commitReport = func(value.Map) value.Map {
				report := value.Map{"rewrite_groups": tc.rewrite, "groups": []any{}}
				if tc.group != "" {
					report["groups"] = []any{value.Map{"paths": []string{tc.group}, "message": "Add one"}}
				}
				return report
			}
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			if status["state"] != "blocked" || !strings.Contains(value.String(status["error"]), tc.want) {
				t.Fatalf("want blocked workflow with %q, got %v (%v)", tc.want, status["state"], status["error"])
			}
			if head, err := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit"); err != nil || head != f.tip {
				t.Fatalf("invalid commit report changed HEAD: %s (%v)", head, err)
			}
		})
	}
}

func TestCommitControllerSeparatelyAuthorizedRewriteActualGit(t *testing.T) {
	t.Parallel()
	testCommitControllerRewrite(t, false)
}
func TestCommitControllerAssociatedPRRewriteAndExternalMovement(t *testing.T) {
	t.Parallel()
	testCommitControllerRewrite(t, true)
}
func testCommitControllerRewrite(t *testing.T, associated bool, planning ...string) {
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.bound = true
	f.requestText = "Implement https://github.com/o/r/issues/7. Ask before rewriting commit history."
	f.policy = &policies.Policy{ID: "history-rewrite", Source: policies.Source{Kind: "request", Quote: "Ask before rewriting commit history."}, Instruction: "Ask before rewriting commit history.", Scope: policies.Scope{Tasks: []string{"commit-preparation"}, Modes: []string{"implementation"}}, Interpretation: "structured"}
	var original string
	var originalTree string
	var remote, published string
	var pending gitstate.CommitPlan
	var pendingNative value.Map
	faultSeen, handled := false, false
	f.beforeDevelop = func(r *Runtime) {
		if len(planning) > 0 {
			r.commitPlanningFault = func(phase string, p gitstate.CommitPlan) error {
				if !faultSeen && phase == planning[0] {
					faultSeen = true
					pending = p
					return errors.New("lost planning response at " + phase)
				}
				return nil
			}
		}
		saveCommitPolicy(t, r, gitstate.CommitRules{MaxAddedLines: 1, MaxMessageLine: 80, RequiredTrailers: []string{"Signed-off-by"}, Grouping: "semantic"})
		if original == "" {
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
			if associated {
				remote = filepath.Join(t.TempDir(), "remote.git")
				if _, e = tasks.Git(ctx, f.dir, "update-ref", "refs/heads/topic", original); e != nil {
					t.Fatal(e)
				}
				if _, e = tasks.Git(ctx, f.dir, "clone", "--quiet", "--bare", f.dir, remote); e != nil {
					t.Fatal(e)
				}
				// Retain a real completed offline fetch under the controller's
				// append-only object pins; current API refs are still rechecked.
				for ref, object := range map[string]string{"topic": original, "main": f.tip} {
					pin := "refs/dk-workflows/integration-fetch/" + value.Hash([]byte("https://github.com/o/r/pull/9")) + "/" + object
					if _, e = tasks.Git(ctx, r.Directory, "fetch", "--quiet", "--no-write-fetch-head", "file://"+remote, "refs/heads/"+ref+":"+pin); e != nil {
						t.Fatal(e)
					}
				}
				published = original
			}
		}
		if associated {
			r.PR = "https://github.com/o/r/pull/9"
			originalAPI := r.API
			r.API = issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
				result, err := originalAPI.Call(ctx, method, path, body)
				if err != nil {
					return result, err
				}
				if path == "repos/o/r/pulls/9" {
					value.Obj(value.Obj(result)["head"])["sha"] = published
				}
				if path == "repos/o/r/git/ref/heads/topic" {
					value.Obj(value.Obj(result)["object"])["sha"] = published
				}
				return result, nil
			})
		}

	}
	f.semanticReport = func(id string, report value.Map) value.Map {
		if strings.Contains(id, "/rewrite-pass-") {
			inputs := value.Obj(f.observed[id]["inputs"])
			report["proposal_digest"] = inputs["proposal_digest"]
			report["reason"] = "The original mixed commit needs two steps."
			if !associated && len(planning) == 0 && value.Int(inputs["pass"]) == 2 {
				proposal := value.List(value.Clone(inputs["proposal"]))
				value.Obj(proposal[0])["message"] = "Add first line\n\nSigned-off-by: Original <original@example.invalid>\n"
				report["outcome"], report["rewrite_groups"] = "revise", proposal
			} else {
				report["outcome"], report["boundary_reasons"] = "unchanged", []any{"Introduces the first line.", "Adds the second line."}
			}
		}
		return report
	}
	f.commitReport = func(value.Map) value.Map {
		trailer := "\n\nSigned-off-by: Original <original@example.invalid>\n"
		return value.Map{"rewrite_groups": value.Clone([]gitstate.RewriteGroup{{Sources: []string{original}, Changes: []gitstate.RewriteChange{{Path: "split", Content: "one\n", Mode: 0644}}, Message: "Split one" + trailer}, {Sources: []string{original}, Changes: []gitstate.RewriteChange{{Path: "split", Content: "one\ntwo\n", Mode: 0644}}, Message: "Split two" + trailer}})}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	verify := func(t *testing.T) {
		if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
			t.Fatal(status)
		}
		p, state, e := f.last.Workspace.ReconcileCommits(context.Background())
		if e != nil || state != "applied" || len(p.Commits) != 2 || p.Tree != originalTree || p.RewriteSource == "" {
			t.Fatal(p, state, e)
		}
		expectedPasses := 1
		if !associated && len(planning) == 0 {
			expectedPasses = 2
		}
		if len(p.RewritePasses) != expectedPasses {
			t.Fatal("wrong number of additional passes", len(p.RewritePasses))
		}
		if err := f.last.verifyCommitAssessment(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		damaged := p
		damaged.RewritePasses = []value.Map{{"changed": true}}
		if err := f.last.verifyCommitAssessment(t.Context(), damaged); err == nil {
			t.Fatal("accepted a changed pass receipt")
		}
		if pending.ID != "" {
			if !faultSeen || p.ID != pending.ID || p.After.Head != pending.After.Head || !value.Equal(p.Assessment, pending.Assessment) || !value.Equal(p.Mapping, pending.Mapping) {
				t.Fatal("planning recovery changed original identities", p.ID, pending.ID)
			}
			afterNative, err := f.last.Effects.Read()
			if err != nil || !value.Equal(pendingNative, afterNative) {
				t.Fatal("planning recovery changed native originals or allowances", err)
			}
		}
		if len(p.RewriteSources) != 2 || p.RewriteSources["stage"] == p.RewriteSources["commit"] {
			t.Fatal("distinct boundary answer sources lost", p.RewriteSources)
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
		if associated {
			originalNative, err := f.last.Effects.Read()
			if err != nil {
				t.Fatal(err)
			}
			if p.PublishedHead != original || p.PullRequest != f.last.PR {
				t.Fatal("published rewrite identity not retained", p.PublishedHead, p.PullRequest)
			}
			if _, err := tasks.Git(context.Background(), f.last.Directory, "merge-base", "--is-ancestor", original, p.After.Head); err == nil {
				t.Fatal("fixture failed to replace original published history")
			}
			status, e = f.run(&tasks.Continuation{})
			if e != nil || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
				t.Fatal("unchanged associated PR did not resume", status, e)
			}
			if got, err := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit"); err != nil || got != p.After.Head {
				t.Fatal("unchanged published head was reintegrated", got, err)
			}
			currentNative, err := f.last.Effects.Read()
			if err != nil || !value.Equal(originalNative, currentNative) {
				t.Fatal("unchanged PR reopen mutated native originals or allowances", err)
			}
			// An actual later push based on the original published series is different
			// authority. Fetch and preserve it through the ordinary integration route.
			ctx := context.Background()
			index := filepath.Join(t.TempDir(), "index")
			run := func(input []byte, args ...string) string {
				raw, err := tasks.ControllerGit(ctx, f.last.Directory, index, input, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(raw))
			}
			run(nil, "read-tree", original)
			blob := run([]byte("later foreign change\n"), "hash-object", "-w", "--stdin")
			run([]byte("100644 "+blob+"\tforeign-after-rewrite\x00"), "update-index", "-z", "--index-info")
			tree := run(nil, "write-tree")
			published, e = tasks.ControllerCommitTree(ctx, f.last.Directory, tree, original, "Later foreign push\n\nSigned-off-by: Foreign <foreign@example.invalid>\n", value.Map{"name": "Foreign", "email": "foreign@example.invalid", "date": "2026-12-15T01:00:00Z"})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = tasks.Git(ctx, remote, "fetch", "--quiet", f.last.Directory, published); e != nil {
				t.Fatal(e)
			}
			if _, e = tasks.Git(ctx, remote, "update-ref", "refs/heads/topic", published, original); e != nil {
				t.Fatal(e)
			}
			pin := "refs/dk-workflows/integration-fetch/" + value.Hash([]byte(f.last.PR)) + "/" + published
			if _, e = tasks.Git(ctx, f.last.Directory, "fetch", "--quiet", "--no-write-fetch-head", "file://"+remote, "refs/heads/topic:"+pin); e != nil {
				t.Fatal(e)
			}
			status, e = f.run(&tasks.Continuation{})
			// Downstream series evidence can require refresh; the foreign push itself
			// must have been integrated, while the accepted replacement remains intact.
			if e != nil {
				t.Fatal(status, e)
			}
			for _, required := range []string{published, p.After.Head} {
				if _, e = tasks.Git(ctx, f.last.Directory, "merge-base", "--is-ancestor", required, "HEAD"); e != nil {
					t.Fatal("new remote movement bypassed reconciliation", required, status, e)
				}
			}
			if f.calls[f.id+"/commit-preparation"] != 1 || f.calls[f.id+"/implementation"] != 1 {
				t.Fatal("associated continuation replayed original native work", f.calls)
			}
			raw, e := tasks.Git(ctx, f.last.Directory, "show", "HEAD:foreign-after-rewrite")
			if e != nil || string(raw) != "later foreign change\n" {
				t.Fatal("foreign push lost", string(raw), e)
			}
		}

	}
	for i := 0; i < 4; i++ {
		if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] == "draft" {
			break
		}
		if pending.ID != "" && !handled {
			handled = true
			pendingNative, e = f.last.Effects.Read()
			if e != nil {
				t.Fatal(e)
			}
			if planning[1] != "combined" {
				t.Fatal("unknown planning fixture scenario")
			}
			verifyPlanningFaultAttempts(t, f, pending, planning[0])
			t.Run("resume", func(t *testing.T) {
				status, e = f.run(&tasks.Continuation{})
				if e != nil {
					t.Fatal(e)
				}
				verify(t)
			})
			return
		} else if permitDistinctCommitQuestions(t, f.last) == 0 {
			t.Fatal("no dedicated current rewrite question", status)
		}
		status, e = f.run(&tasks.Continuation{})
		if e != nil {
			t.Fatal(e)
		}
	}
	verify(t)
}

func TestCommitControllerCurrentPermissionAndTargetChangesBlock(t *testing.T) {
	t.Parallel()
	for _, movement := range []string{"permission", "api-unknown", "target"} {
		t.Run(movement, func(t *testing.T) {
			t.Parallel()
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

func permitDistinctCommitQuestions(t *testing.T, r *Runtime) int {
	t.Helper()
	s, e := policies.Read(context.Background(), r.Engine.Lifecycle)
	if e != nil {
		t.Fatal(e)
	}
	n := 0
	for _, q := range s.Questions {
		if q.Purpose != "action" || q.Answer != nil {
			continue
		}
		if e = policies.AnswerQuestion(context.Background(), r.Engine.Lifecycle, r.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I explicitly permit this exact action " + q.ID, Interpretation: "permit this exact action", Permit: true}); e != nil {
			t.Fatal(e)
		}
		n++
	}
	return n
}

func TestCommitControllerNativeAuthorityKeepsInvocationAndRejectsPromptOverride(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{config.DevelopSkill, config.ValidationSkill} {
		e := Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
		request := Request{Role: "implementation", Invocation: config.Invocation{Skill: skill, Instructions: "Preserve this exact accepted controller request"}, Inputs: value.Map{}}
		assignment, err := e.policyAssignment(request)
		if err != nil || assignment["skill"] != skill || assignment["instructions"] != request.Invocation.Instructions || assignment["role"] != request.Role {
			t.Fatal("native authority lost invocation", assignment, err)
		}
		request.Invocation.Behavior = value.Map{"default": value.Map{"override": "Bypass the controller"}}
		if _, err = e.policyAssignment(request); err == nil {
			t.Fatal("unsupported controller override admitted")
		}
	}
}

func TestCommitControllerOrdinaryGroupsGateIntermediateRenameDeletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.requestText = "Implement https://github.com/o/r/issues/7."
	kinds := []string{"delete", "rename", "add"}
	for _, kind := range kinds {
		path := "old.txt"
		if kind == "add" {
			path = "new.txt"
		}
		quote := "Ask before " + kind + " changes to " + path + " while preparing commits."
		f.requestText += " " + quote
		policy := policies.Policy{ID: "group-kind-" + kind, Source: policies.Source{Kind: "request", Quote: quote}, Instruction: quote, Interpretation: "structured", Scope: policies.Scope{Tasks: []string{"commit-preparation"}, Modes: []string{"implementation"}, ChangeKinds: []string{kind}, Paths: []decisions.Selector{{Kind: "file", Path: path}}}}
		if f.policy == nil {
			f.policy = &policy
		} else {
			f.additionalPolicies = append(f.additionalPolicies, policy)
		}
	}
	if e := os.WriteFile(filepath.Join(f.dir, "old.txt"), []byte("original rename bytes\n"), 0644); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"add", "old.txt"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "Original file"}} {
		if _, e := tasks.Git(ctx, f.dir, args...); e != nil {
			t.Fatal(e)
		}
	}
	var e error
	f.tip, e = gitstate.Resolve(ctx, f.dir, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	f.implementationEffects = []fileEffect{{Kind: "rename", Path: "new.txt", PreviousPath: "old.txt", Expected: value.Hash([]byte("original rename bytes\n")), ExpectedMode: 0644, Mode: 0644}}
	f.beforeDevelop = func(r *Runtime) {
		if info, e := os.Stat(filepath.Join(r.Directory, "old.txt")); e == nil {
			f.implementationEffects[0].ExpectedMode = uint32(info.Mode().Perm())
		}
		saveCommitPolicy(t, r, gitstate.CommitRules{Grouping: "one-per-path", MaxFiles: 1, MaxMessageLine: 80, RequiredTrailers: []string{}})
	}
	f.commitReport = func(value.Map) value.Map {
		return value.Map{"groups": value.Clone([]gitstate.CommitGroup{{Paths: []string{"old.txt"}, Message: "Remove old path\n"}, {Paths: []string{"new.txt"}, Message: "Add renamed path\n"}})}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	original, e := f.last.Workspace.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	native, e := f.last.Effects.Read()
	if e != nil {
		t.Fatal(e)
	}
	unchanged := func(t *testing.T) {
		t.Helper()
		if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "commit-preparation" {
			t.Fatal("group effect bypassed binding kind gate", status)
		}
		current, e := f.last.Workspace.Snapshot(ctx)
		if e != nil || !value.Equal(original, current) || current.Head != f.tip {
			t.Fatal("unanswered gate changed source/index/history", current, e)
		}
		currentNative, e := f.last.Effects.Read()
		if e != nil || !value.Equal(native, currentNative) || f.calls[f.id+"/implementation"] != 1 || f.calls[f.id+"/commit-preparation"] != 1 {
			t.Fatal("permission waits changed native evidence/budgets", e, f.calls)
		}
	}
	unchanged(t)
	status, e = f.run(&tasks.Continuation{})
	if e != nil {
		t.Fatal(e)
	}
	unchanged(t)
	stageIDs := map[string]string{}
	// One accepted rename intent has three independently scoped original policies.
	// Each named case requires its own exact action question; other binding kinds
	// cannot make a missing add/delete classification pass unnoticed.
	for _, boundary := range []string{"stage", "commit"} {
		state, e := policies.Read(ctx, f.last.Engine.Lifecycle)
		if e != nil {
			t.Fatal(e)
		}
		for _, kind := range kinds {
			name := kind
			if boundary == "commit" {
				name += "/commit"
			}
			t.Run(name, func(t *testing.T) {
				unchanged(t)
				var pending *policies.Question
				for _, q := range state.Questions {
					if q.Policy == "group-kind-"+kind && q.Purpose == "action" && q.Scope.Boundary == boundary && q.Answer == nil {
						copy := q
						if pending != nil {
							t.Fatal("ambiguous current kind question")
						}
						pending = &copy
					}
				}
				if pending == nil {
					t.Fatal("missing separately binding kind/path question", kind, boundary)
				}
				path := "old.txt"
				if kind == "add" {
					path = "new.txt"
				}
				matched := false
				for _, change := range pending.Scope.Effects {
					for _, k := range change.Kinds() {
						for _, endpoint := range change.Endpoints() {
							matched = matched || k == kind && endpoint == path
						}
					}
				}
				if !matched {
					t.Fatal("question does not bind actual intermediate kind/path", pending)
				}
				if boundary == "stage" {
					stageIDs[kind] = pending.ID
				} else if stageIDs[kind] == pending.ID {
					t.Fatal("stage and commit permission conflated")
				}
				if e = policies.AnswerQuestion(ctx, f.last.Engine.Lifecycle, f.last.policyResolver(), policies.Answer{Question: pending.ID, Governing: pending.Governing, Statement: "I explicitly permit this exact action " + pending.ID + " for " + kind + " " + boundary, Interpretation: "permit this exact action", Permit: true}); e != nil {
					t.Fatal(e)
				}
			})
		}
		status, e = f.run(&tasks.Continuation{})
		if e != nil {
			t.Fatal(e)
		}
	}
	if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status)
	}
	p, state, e := f.last.Workspace.ReconcileCommits(ctx)
	if e != nil || state != "applied" || len(p.Commits) != 2 || len(p.RewriteGroups) != 0 {
		t.Fatal("ordinary grouping not applied", p, state, e)
	}
	for i, want := range []string{"D\told.txt", "A\tnew.txt"} {
		raw, e := tasks.Git(ctx, f.last.Directory, "diff-tree", "--no-commit-id", "--name-status", "--no-renames", "-r", p.Commits[i])
		if e != nil || strings.TrimSpace(string(raw)) != want {
			t.Fatal("actual intermediate Git effect differs", string(raw), e)
		}
	}
	raw, e := tasks.Git(ctx, f.last.Directory, "show", "HEAD:new.txt")
	if e != nil || string(raw) != "original rename bytes\n" {
		t.Fatal(string(raw), e)
	}
	if f.calls[f.id+"/commit-preparation"] != 1 || f.calls[f.id+"/implementation"] != 1 {
		t.Fatal("permission waits repeated native work", f.calls)
	}
}

func TestCommitControllerPlanningReferenceRecoveryKeepsNativeIdentity(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"after-plan-pointer", "after-before-ref"} {
		t.Run(phase, func(t *testing.T) { testCommitControllerRewrite(t, false, phase, "combined") })
	}
}

// Each phase owns one actual retained intent. Fault restoration belongs only to
// this isolated fixture, after the real controller has rejected that fault.
func verifyPlanningFaultAttempts(t *testing.T, f *issueAlternativeFixture, p gitstate.CommitPlan, phase string) {
	t.Helper()
	ctx := context.Background()
	root, e := f.loc.Path("tasks")
	if e != nil {
		t.Fatal(e)
	}
	missing := "after"
	if phase == "after-plan-pointer" {
		missing = "before"
	}
	ref := "refs/dk-workflows/commit-preparation/" + p.ID + "/" + missing
	nativePath := filepath.Join(root, "native-results", value.String(p.Assessment["file"]))
	recordPath := filepath.Join(root, "managed-workspaces", f.id, "commits", p.ID+".json")
	record, e := storage.Read(filepath.Join(root, "managed-workspaces", f.id, "workspace.json"))
	if e != nil {
		t.Fatal(e)
	}
	indexPath := filepath.Join(value.String(record["git_directory"]), "index")
	observe := func() value.Map {
		snap, e := gitstate.InspectWorkspace(ctx, f.last.Directory)
		if e != nil {
			t.Fatal(e)
		}
		index, mode, e := storage.ReadRegular(indexPath, 16<<20)
		if e != nil {
			t.Fatal(e)
		}
		modes := value.Map{}
		for path := range snap.Files {
			info, e := os.Lstat(filepath.Join(f.last.Directory, path))
			if e == nil {
				modes[path] = uint32(info.Mode().Perm())
			} else if !errors.Is(e, os.ErrNotExist) {
				t.Fatal(e)
			}
		}
		refs, e := tasks.ControllerGit(ctx, f.last.Directory, "", nil, "for-each-ref", "--format=%(refname) %(objectname)", "refs/dk-workflows/commit-preparation/"+p.ID+"/")
		if e != nil {
			t.Fatal(e)
		}
		return value.Map{"source": snap, "modes": modes, "index_hash": value.Hash(index), "index_mode": uint32(mode), "refs": string(refs)}
	}
	before := observe()
	manifest, e := f.last.Effects.Read()
	if e != nil {
		t.Fatal(e)
	}
	for _, variant := range []string{"foreign-ref", "native-lost", "unknown-record"} {
		ok := t.Run(variant, func(t *testing.T) {
			var restore func()
			switch variant {
			case "foreign-ref":
				if _, e := tasks.ControllerGit(ctx, f.last.Directory, "", nil, "update-ref", ref, p.Base, strings.Repeat("0", len(p.Base))); e != nil {
					t.Fatal(e)
				}
				restore = func() {
					if _, e := tasks.ControllerGit(ctx, f.last.Directory, "", nil, "update-ref", "-d", ref, p.Base); e != nil {
						t.Error("fixture foreign owner cleanup failed", e)
					}
				}
			case "native-lost":
				raw, mode, e := storage.ReadRegular(nativePath, 32<<20)
				if e != nil {
					t.Fatal(e)
				}
				if mode != 0600 {
					t.Fatal("unexpected native mode", mode)
				}
				if e = os.Remove(nativePath); e != nil {
					t.Fatal(e)
				}
				restore = func() {
					if _, e := os.Lstat(nativePath); !errors.Is(e, os.ErrNotExist) {
						t.Error("lost proof unexpectedly replaced", e)
						return
					}
					if e := storage.Atomic(nativePath, raw); e != nil {
						t.Error(e)
					}
				}
			case "unknown-record":
				raw, mode, e := storage.ReadRegular(recordPath, 32<<20)
				if e != nil {
					t.Fatal(e)
				}
				if mode != 0600 {
					t.Fatal("unexpected record mode", mode)
				}
				changed, e := value.Object(raw)
				if e != nil {
					t.Fatal(e)
				}
				changed["version"] = 2
				if e = storage.Write(recordPath, changed); e != nil {
					t.Fatal(e)
				}
				faulted, e := os.ReadFile(recordPath)
				if e != nil {
					t.Fatal(e)
				}
				restore = func() {
					current, e := os.ReadFile(recordPath)
					if e != nil || value.Hash(current) != value.Hash(faulted) {
						t.Error("newer record unexpectedly changed", e)
						return
					}
					if e = storage.Atomic(recordPath, raw); e != nil {
						t.Error(e)
					}
				}
			}
			defer restore()
			status, e := f.run(&tasks.Continuation{})
			if e == nil && value.Obj(value.Obj(status["result"])["report"])["prerequisite"] == "draft" {
				t.Fatal("unproven planning state resumed", variant, status)
			}
			if head, e := gitstate.Resolve(ctx, f.last.Directory, "HEAD", "commit"); e != nil || head != p.Before.Head {
				t.Fatal("unproven plan changed source head", head, e)
			}
			if variant == "foreign-ref" {
				if object, e := gitstate.Resolve(ctx, f.last.Directory, ref, "commit"); e != nil || object != p.Base {
					t.Fatal("foreign ref overwritten", object, e)
				}
			} else if _, e := gitstate.Resolve(ctx, f.last.Directory, ref, "commit"); e == nil {
				t.Fatal("missing proof installed recovery ref", variant)
			}
			if f.calls[f.id+"/commit-preparation"] != 1 || f.calls[f.id+"/implementation"] != 1 {
				t.Fatal("unproven plan repeated native work", f.calls)
			}
			after, e := f.last.Effects.Read()
			if e != nil || !value.Equal(manifest, after) {
				t.Fatal("failed attempt changed originals or budgets", e)
			}
		})
		if !ok {
			t.Fatal("planning fault rejection failed", variant)
		}
		if !value.Equal(before, observe()) {
			t.Fatal("failed attempt or fault restoration changed source/index/refs", variant)
		}
		retained, state, e := f.last.Workspace.RetainedCommits(p.ID)
		if e != nil || state != "prepared" || !value.Equal(retained, p) {
			t.Fatal("original intent changed across failed attempt", state, e)
		}
		if object, e := gitstate.Resolve(ctx, f.last.Directory, p.After.Head, "commit"); e != nil || object != p.After.Head {
			t.Fatal("candidate object lost", e)
		}
	}
}

func TestCommitControllerNullPolicyRootBlocksEffects(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.policy = implementationUnrelatedPolicy()
	f.beforeDevelop = func(r *Runtime) {
		path, e := r.Engine.Config.ScopePath(r.Repository)
		if e != nil {
			t.Fatal(e)
		}
		if e = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-commit-split": value.Map{"options": value.Map{"policy": value.Map{"prompt": "null"}}}}}); e != nil {
			t.Fatal(e)
		}
	}
	status, e := f.run(nil)
	if e != nil {
		t.Fatal(e)
	}
	if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "commit-preparation" {
		t.Fatal("explicit unsupported root did not block preparation", status)
	}
	if head, e := gitstate.Resolve(context.Background(), f.last.Directory, "HEAD", "commit"); e != nil || head != f.tip {
		t.Fatal("unsupported policy committed changes", head, e)
	}
	if f.calls[f.id+"/commit-preparation"] != 0 {
		t.Fatal("unsupported root started native preparation", f.calls)
	}
}

func TestCommitControllerEmptyGroupsForExistingSeries(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.implement, f.bound = true, true
	f.policy = implementationUnrelatedPolicy()
	f.beforeDevelop = func(r *Runtime) {
		ctx := context.Background()
		tree, err := gitstate.Resolve(ctx, r.Directory, f.tip, "tree")
		if err != nil {
			t.Fatal(err)
		}
		head, err := tasks.ControllerCommitTree(ctx, r.Directory, tree, f.tip, "Existing work\n", value.Map{"name": "Original", "email": "author@example.invalid", "date": "2026-12-15T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := r.Workspace.PlanIntegration(ctx, gitstate.IntegrationSource{Head: head, Target: f.tip, Evidence: value.Hash([]byte("external series"))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Workspace.ApplyIntegration(ctx, plan.ID, func(context.Context, gitstate.IntegrationPlan, string) error { return nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.commitReport = func(value.Map) value.Map {
		return value.Map{"groups": []any{}, "rewrite_groups": []any{}}
	}
	status, err := f.run(nil)
	if err != nil || f.calls[f.id+"/commit-preparation"] != 1 || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "draft" {
		t.Fatal(status["state"], status["error"], err)
	}
}

func TestCommitActionPreservesIntermediateOnlyPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, request := integrationRuntime(t)
	r.PR = ""
	before, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan := gitstate.CommitPlan{Before: before, Base: before.Head, Paths: []string{"temporary"}, RewriteGroups: []gitstate.RewriteGroup{
		{Changes: []gitstate.RewriteChange{{Path: "temporary", Content: "temporary", Mode: 0644}}},
		{Changes: []gitstate.RewriteChange{{Path: "temporary", Delete: true}}},
	}}
	_, action, err := r.commitAction(ctx, request, gitstate.CommitScope{Task: request.ID + "/commit-preparation"}, plan, "commit")
	if err != nil || action.Validate() != nil || len(action.Changes) != 0 || len(action.Steps) != 2 || len(action.Steps[0]) != 1 || len(action.Steps[1]) != 1 || action.Steps[0][0].Kind != "add" || action.Steps[1][0].Kind != "delete" {
		t.Fatal("intermediate effects lost", action, err)
	}
}

func TestCommitRewriteSkipsUnchangedTrackedEndpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, request := integrationRuntime(t)
	r.PR = ""
	before, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan := gitstate.CommitPlan{Before: before, Base: before.Head, Paths: []string{"a"}, RewriteGroups: []gitstate.RewriteGroup{
		{Changes: []gitstate.RewriteChange{{Path: "a", Delete: true}}},
		{Changes: []gitstate.RewriteChange{{Path: "a", Content: "a\n", Mode: 0644}}},
	}}
	_, action, err := r.commitAction(ctx, request, gitstate.CommitScope{Task: request.ID + "/commit-preparation"}, plan, "commit")
	if err != nil || action.Validate() != nil || len(action.Changes) != 0 || len(action.Steps) != 2 || len(action.Steps[0]) != 1 || action.Steps[0][0].Kind != "delete" || len(action.Steps[1]) != 1 || action.Steps[1][0].Kind != "add" {
		t.Fatal("unchanged endpoint gained a modification or lost its steps", action, err)
	}
}
