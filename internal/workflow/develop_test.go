package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type issueAlternativeFixture struct {
	nativeMu                           sync.Mutex
	nativeCall                         func(context.Context, string, agents.Request) error
	nativeResponse                     func(string, agents.Request, []byte) (agents.Response, error)
	iterationOptions                   value.Map
	validation                         *config.ValidationOptions
	inputs                             value.Map
	minimalInputs                      bool
	iterationValidation                string
	iterationEffects                   []fileEffect
	semanticReport                     func(string, value.Map) value.Map
	semanticResult                     func(string, value.Map) (value.Map, error)
	nativeResult                       func(Request, value.Map) error
	backendReturned                    func(string, bool, error)
	runtimeSetup                       func(*Runtime) error
	afterDevelop                       func(*Runtime, Outcome) error
	observationTimeout                 time.Duration
	apiOverride                        func() github.API
	publication                        *plugin.InitialPublication
	manageReadiness                    bool
	commitReport                       func(value.Map) value.Map
	requestText                        string
	beforeDevelop                      func(*Runtime)
	implementationFault                func(string) error
	implementationEffects              []fileEffect
	implement                          bool
	scopeConflict                      bool
	secondaryID                        string
	additionalPolicies                 []policies.Policy // optional isolated compound-policy fixture
	policy                             *policies.Policy
	closed                             chan error
	multiscope                         bool
	designA, winner, savedModel        string
	nativeModel                        string
	preparedModels                     map[string]string
	move                               string
	originless                         bool
	bound                              bool
	tip                                string
	sibling                            bool
	pending                            bool
	t                                  *testing.T
	loc                                storage.Locations
	dir, runtime, id, body, fail, mode string
	calls                              map[string]int
	last                               *Runtime
	lastDevelop                        Outcome
	observed                           map[string]value.Map
}

func newIssueAlternativeFixture(t *testing.T) *issueAlternativeFixture {
	t.Helper()
	f := &issueAlternativeFixture{t: t, loc: storage.Locations{Home: t.TempDir()}, dir: t.TempDir(), runtime: t.TempDir(), body: "Implement parser\n- [ ] Preserve bytes", mode: "semi-manual", calls: map[string]int{}, observed: map[string]value.Map{}}
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		if _, err := tasks.Git(context.Background(), f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"branch", "-M", "main"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "fixture base"}} {
		if _, err := tasks.Git(context.Background(), f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	tip, err := tasks.Git(context.Background(), f.dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	f.tip = strings.TrimSpace(string(tip))
	if err := storage.Atomic(filepath.Join(f.runtime, ".universal-runtime"), []byte("universal-ai-sdk-native-v2\n")); err != nil {
		t.Fatal(err)
	}
	return f
}

type issueAlternativeAPI func(context.Context, string, string, value.Map) (any, error)

func (f issueAlternativeAPI) Call(ctx context.Context, m, p string, b value.Map) (any, error) {
	return f(ctx, m, p, b)
}
func (f *issueAlternativeFixture) api() github.API {
	if f.apiOverride != nil {
		return f.apiOverride()
	}
	return issueAlternativeAPI(func(_ context.Context, method, path string, body value.Map) (any, error) {
		if method == "POST" && path == "graphql" && strings.Contains(value.String(body["query"]), "requiredStatusChecks") {
			return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil}}}}, nil
		}
		if method != "GET" {
			return nil, errors.New("fixture prohibits external mutations")
		}
		switch path {
		case "repos/o/r":
			return value.Map{"default_branch": "main", "permissions": value.Map{"push": true}}, nil
		case "repos/o/r/issues/7":
			return value.Map{"number": 7, "html_url": "https://github.com/o/r/issues/7", "title": "Parser", "body": f.body, "updated_at": "2026-12-14T00:00:00Z"}, nil
		case "repos/o/r/pulls/9":
			head, base := "head", "base"
			if f.bound {
				head, base = f.tip, f.tip
			}
			return value.Map{"number": 9, "html_url": "https://github.com/o/r/pull/9", "state": "open", "draft": true, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": base, "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
		case "repos/o/r/git/ref/heads/main":
			if f.bound || f.implement {
				return value.Map{"object": value.Map{"sha": f.tip}}, nil
			}
			return value.Map{"object": value.Map{"sha": "base"}}, nil
		case "repos/o/r/git/ref/heads/topic":
			if f.bound {
				return value.Map{"object": value.Map{"sha": f.tip}}, nil
			}
			return value.Map{"object": value.Map{"sha": "head"}}, nil
		case "user":
			return value.Map{"id": 7}, nil
		}
		if strings.HasPrefix(path, "repos/o/r/pulls?state=all") {
			return []any{}, nil
		}
		switch {
		case strings.Contains(path, "/check-runs?"):
			return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "name": "fixture", "head_sha": f.tip, "status": "completed", "conclusion": "success", "app": value.Map{"slug": "fixture", "id": 7}}}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		case strings.HasPrefix(path, "repos/o/r/actions/runs?"):
			return value.Map{"total_count": 0, "workflow_runs": []any{}}, nil
		case strings.HasPrefix(path, "repos/o/r/rules/branches/main?"):
			return []any{}, nil
		}
		return nil, fmt.Errorf("unexpected fixture read %s", path)
	})
}
func issueAssessment() value.Map {
	return value.Map{"purpose": "parser behavior", "scope": "whole issue", "rationale": "feature", "work_type": "feature", "mandatory_constraints": []any{"preserve bytes"}, "rubrics": []any{value.Map{"id": "whole", "scope": "whole issue", "rationale": "behavior", "evidence": []any{"issue:7"}, "work_type": "feature", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": value.Map{"0": "unsupported", "50": "partial", "100": "verified"}}}}}
}
func fixtureAssessmentRows(report value.Map) value.Map {
	report = value.Clone(report).(value.Map)
	if report["summary"] == nil {
		report["summary"] = "Assessed the requirements."
	}
	for _, raw := range value.List(report["rubrics"]) {
		rubric := value.Obj(raw)
		weights, anchors := value.Obj(rubric["weights"]), value.Obj(rubric["anchors"])
		criteria := make([]any, 0, len(weights))
		for _, id := range slices.Sorted(maps.Keys(weights)) {
			criteria = append(criteria, value.Map{"id": id, "weight": weights[id], "anchors": anchors[id]})
		}
		rubric["criteria"] = criteria
		delete(rubric, "weights")
		delete(rubric, "anchors")
	}
	return report
}

func issueSolution(id, kind string, rating int) value.Map {
	m := value.Map{"id": id, "kind": kind, "production_loc": value.Map{"min": 1, "expected": 2, "max": 3, "reason": "bounded"}, "complexity": 10, "intrusiveness": 10, "feasible": true, "recommended": true, "material_doubts": []any{}, "evidence": []any{"issue:7"}, "ratings": value.Map{"quality": rating}, "rating_evidence": value.Map{"quality": "preserves mandatory requirements"}}
	for _, k := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
		m[k] = id + " evidence for " + k
	}
	return m
}
func (f *issueAlternativeFixture) manager() *plugin.Manager {
	f.t.Helper()
	path, _ := (config.Loader{Locations: f.loc}).ScopePath("")
	if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-issue-alternatives": value.Map{"options": value.Map{"selection": value.Map{"mode": f.mode}}}}}); err != nil {
		f.t.Fatal(err)
	}
	if f.savedModel != "" {
		settings, err := storage.Read(path)
		if err != nil {
			f.t.Fatal(err)
		}
		value.Obj(value.Obj(settings["skill_defaults"])["dk-workflows:dk-issue-alternatives"])["agent"] = value.Map{"model": f.savedModel}
		if err = storage.Write(path, settings); err != nil {
			f.t.Fatal(err)
		}
	}
	if f.iterationOptions != nil {
		settings, err := storage.Read(path)
		if err != nil {
			f.t.Fatal(err)
		}
		value.Obj(settings["skill_defaults"])["dk-workflows:dk-pr-iter"] = value.Map{"options": f.iterationOptions}
		if err = storage.Write(path, settings); err != nil {
			f.t.Fatal(err)
		}
	}
	m, err := plugin.New(context.Background(), f.loc, func(context.Context, string, plugin.Input) (value.Map, error) {
		return nil, errors.New("unrelated runner")
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := m.Close(ctx)
		if f.closed != nil {
			f.closed <- err
		}
		if err != nil {
			f.t.Errorf("fixture manager shutdown: %v", err)
		}
	})
	m.GitHub = func(string, string) github.API { return f.api() }
	m.DevelopmentRunner = func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		f.id = id
		control, err := tasks.OpenWorkflow(f.loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		w := &SDKWorker{Provider: agents.Codex, Model: "gpt-fixture", Directory: in.Directory, Config: config.Loader{Locations: f.loc}, Repository: in.SelectedDevelopment.Repository}
		if f.nativeModel != "" {
			w.Model = f.nativeModel
		}
		w.OnResult = func(request Request, result agents.Result) error {
			err := w.RecordResult(request, result)
			if f.nativeResult != nil {
				raw, _ := json.Marshal(result)
				native, parseErr := value.Object(raw)
				return errors.Join(err, parseErr, f.nativeResult(request, native))
			}
			return err
		}
		w.OnPrepared = func(request Request, agent agents.AgentConfig, _ string) error {
			f.nativeMu.Lock()
			defer f.nativeMu.Unlock()
			if f.preparedModels == nil {
				f.preparedModels = map[string]string{}
			}
			f.preparedModels[request.ID] = agent.Model
			return nil
		}
		w.AssignmentSetup = func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
			return InstallAssignment(ctx, f.runtime, p, r, w.Config, w.Repository, "")
		}
		w.AssignmentReader = func(name string) (agents.Tool, error) { return AssignmentReader(f.runtime, name) }
		w.Backend = leafBackend(func(ctx context.Context, native agents.Request) (response agents.Response, runErr error) {
			assignment, returned := "", false
			defer func() {
				if f.backendReturned != nil {
					f.backendReturned(assignment, returned, runErr)
				}
			}()
			payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
			if err != nil {
				return agents.Response{}, err
			}
			assignment = value.String(payload["assignment"])
			f.nativeMu.Lock()
			f.calls[assignment]++
			f.observed[assignment] = payload
			f.nativeMu.Unlock()
			if f.nativeCall != nil {
				if err := f.nativeCall(ctx, assignment, native); err != nil {
					returned = true
					return agents.Response{}, err
				}
			}
			if strings.Contains(assignment, "/pr-iteration/") && payload["role"] == "implementation" && f.iterationValidation != "" {
				found := false
				for _, tool := range native.Agent.Tools {
					if tool.Name == "run_validation" {
						found = true
						raw, _ := json.Marshal(value.Map{"operation": f.iterationValidation})
						if _, err := tool.Execute(ctx, raw); err != nil {
							return agents.Response{}, err
						}
					}
				}
				if !found {
					return agents.Response{}, errors.New("selected validation capability unavailable")
				}
			}
			effects := f.implementationEffects
			if strings.Contains(assignment, "/pr-iteration/") || strings.Contains(assignment, "/ci-repair/") {
				effects = f.iterationEffects
			}
			if payload["role"] == "implementation" && f.implement {
				for _, effect := range effects {
					found := false
					for _, tool := range native.Agent.Tools {
						if tool.Name != "apply_file_effect" {
							continue
						}
						found = true
						raw, _ := json.Marshal(effect)
						if _, err := tool.Execute(ctx, raw); err != nil {
							return agents.Response{}, err
						}
					}
					if !found {
						return agents.Response{}, errors.New("implementation child lacks controller edit capability")
					}
				}
			}
			inputs := value.Obj(payload["inputs"])
			report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"issue:7"}}
			switch {
			case strings.HasSuffix(assignment, "/decisions-requirements/reconcile") || strings.HasSuffix(assignment, "/decisions-selection/reconcile"):
				report["decisions"], report["open_questions"] = []any{}, []any{}
			case payload["role"] == "repository-decision-plan-areas":
				report["areas"] = []any{}
				report["summary"] = "Inspected the pinned fixture inventory."
			case payload["role"] == "repository-decision-discover" || payload["role"] == "repository-decision-maintenance":
				report["candidates"] = []any{}
				report["boundaries"], report["questions"] = []any{}, []any{}
				report["summary"] = "Inspected the pinned fixture evidence."
			case payload["role"] == "repository-decision-semantic-search":
				report["matched_ids"] = []any{}
			case strings.HasSuffix(assignment, "/assessment"):
				report = value.Merge(report, issueAssessment())
				if f.multiscope {
					second := value.Clone(value.Obj(value.List(report["rubrics"])[0])).(value.Map)
					second["id"], second["scope"] = "secondary", "whole issue secondary evidence"
					report["rubrics"] = append(value.List(report["rubrics"]), second)
				}
			case strings.HasSuffix(assignment, "/commit-preparation"):
				paths := value.List(inputs["owned_changes"])
				report = value.Merge(report, value.Map{"summary": "Reviewed the accepted commit groups.", "groups": []any{value.Map{"paths": paths, "message": "Prepare accepted implementation\n"}}, "concerns": []any{}})
				if f.commitReport != nil {
					report = value.Merge(report, f.commitReport(inputs))
				}
			case strings.Contains(assignment, "/comparison-evidence-"):
				report = value.Merge(report, value.Map{"summary": "Verified the original comparison evidence.", "rubric": inputs["rubric"],
					"target_revision": inputs["target_revision"], "options_binding_sha256": inputs["options_binding_sha256"]})
			case strings.Contains(assignment, "/comparison-"):
				a, b := issueSolution("a", "alternative", 90), issueSolution("b", "smallest", 60)
				if inputs["rubric"] == "secondary" {
					if f.secondaryID != "" {
						a["id"] = f.secondaryID
					}
					if f.scopeConflict {
						a["approach"] = "A mutually exclusive regex patch instead of the settled streaming design"
					}
				}
				if f.designA != "" {
					a["approach"] = f.designA
				}
				if f.winner == "b" {
					a["ratings"], b["ratings"] = value.Map{"quality": 60}, value.Map{"quality": 90}
				}
				report = value.Merge(report, value.Map{"rubric": inputs["rubric"], "target_revision": inputs["target_revision"], "alternative_coverage": "all materially distinct whole-problem approaches", "solutions": []any{a, b}})
			case strings.Contains(assignment, "/selection-"):
				var choice any = value.Obj(value.List(value.Obj(inputs["comparison"])["solutions"])[0])["id"]
				rejected := "b"
				if f.winner == "b" {
					choice, rejected = "b", "a"
				}
				if f.mode == "manual" || f.pending {
					choice = nil
				}
				report = value.Merge(report, value.Map{"mode": "auto", "choice": choice, "confident": !f.pending, "sensitivity": "stable under LOC and complexity uncertainty", "reason": "clear quality advantage", "rejection_reasons": value.Map{rejected: "weaker edge coverage"}})
			case strings.Contains(assignment, "/resolution-"):
				answer := value.Obj(inputs["answer"])
				reject := "b"
				if answer["choice"] == "b" {
					reject = "a"
				}
				report = value.Merge(report, value.Map{"mode": "manual", "choice": answer["choice"], "user_source": answer["user_source"], "reason": "scoped user choice", "rejection_reasons": value.Map{reject: "explicitly rejected"}, "evidence": []any{answer["user_source"]}})
			}
			if f.fail != "" && strings.HasSuffix(assignment, f.fail) {
				report["complete"] = false
			}
			if f.move != "" && strings.HasSuffix(assignment, f.move) {
				f.body += "\n- [ ] Changed during assessment"
			}
			if strings.Contains(native.Agent.Instructions, ciRepairRawImplementationGuide) {
				report["concerns"] = []any{}
			}
			if f.semanticReport != nil {
				report = f.semanticReport(assignment, report)
			}
			if f.semanticResult != nil {
				var err error
				report, err = f.semanticResult(assignment, report)
				if err != nil {
					returned = true
					return agents.Response{}, err
				}
			}
			report = completionFixtureReport(report)
			structuredAssessment := strings.HasSuffix(assignment, "/issue-alternatives/assessment") && native.Agent.OutputSchema != nil
			if structuredAssessment {
				report = fixtureAssessmentRows(report)
			}
			structuredComparison := strings.Contains(assignment, "/comparison-") && native.Agent.OutputSchema != nil
			if structuredComparison {
				checkSchema := value.Obj(value.Obj(native.Agent.OutputSchema["properties"])["checklist"])
				variants := value.List(value.Clone(value.Obj(checkSchema["items"])["anyOf"]))
				if !value.Text(report["summary"]) {
					report["summary"] = "Compared the exact fixture designs."
				}
				for _, raw := range value.List(report["checklist"]) {
					item := value.Obj(raw)
					if item["reason"] == nil {
						item["reason"] = ""
					}
					if item["evidence"] == nil {
						item["evidence"] = []any{}
					}
					if len(variants) != 0 && item["status"] == "completed" {
						refs := map[string]string{"scope": "alternative_coverage", "evidence": "solutions", "validation": "evidence", "deliverables": "solutions"}
						item["evidence"] = []any{refs[value.String(item["id"])]}
						if value.Obj(value.Obj(variants[0])["properties"])["reason"] == nil {
							delete(item, "reason")
							if item["id"] == "scope" {
								item["evidence"] = []any{"alternative_coverage", "solutions"}
							}
						}
					}
				}
			}
			structuredReview := value.Obj(inputs[publishedDevelopmentReviewInput]) != nil && native.Agent.OutputSchema != nil
			if structuredReview && !value.Text(report["summary"]) {
				report["summary"] = "Reviewed the exact draft head."
			}
			structuredSearch := payload["role"] == "repository-decision-semantic-search" && native.Agent.OutputSchema != nil
			if structuredSearch {
				report = value.Map{"complete": report["complete"], "matched_ids": report["matched_ids"]}
			}
			raw, _ := value.Canonical(report)
			returned = true
			if f.nativeResponse != nil {
				return f.nativeResponse(assignment, native, raw)
			}
			response = agents.Response{Text: string(raw)}
			if structuredSearch || structuredReview || structuredAssessment || structuredComparison {
				response.Structured = raw
			}
			return response, nil
		})
		e := &Engine{Config: w.Config, Repository: w.Repository, Worker: w, Lifecycle: control, ExecutionIdentity: "offline development v1"}
		e.Freshness = func(ctx context.Context, r Request) (tasks.Capture, error) {
			return w.continuationCapture(ctx, r, "offline bounded tools v1", filepath.Join(f.runtime, ".universal-runtime"))
		}
		runtimeRepository := w.Repository
		if in.LinkedPR != "" {
			runtimeRepository = in.LinkedRepository
		}
		r := &Runtime{Engine: e, Locations: f.loc, Repository: runtimeRepository, DevelopmentRepository: w.Repository, PR: in.LinkedPR, Directory: in.Directory, API: f.api()}
		if f.bound {
			r.DecisionWorker = &DecisionInvestigator{runtimeResource: filepath.Join(f.runtime, ".universal-runtime"), Base: w, Locations: f.loc, Directory: in.Directory, API: f.api(), Start: tasks.StartOptions{Run: id, Cycle: id}}
			r.Bind()
		}
		if f.implement {
			workspace, err := gitstate.OpenWorkspace(f.loc, id, in.WorkspaceSource, in.WorkspaceIdentity)
			if err != nil {
				return nil, err
			}
			store, err := tasks.NewImplementationStore(f.loc, w.Repository, "", in.Directory)
			if in.LinkedPR != "" {
				store, err = tasks.New(f.loc, runtimeRepository, in.LinkedPR, in.Directory)
			}
			if err != nil {
				return nil, err
			}
			r.Workspace, r.Effects = workspace, store
			e.Workspace = workspace
			e.ReconcileEffects = r.ReconcileImplementationEffects
			e.PolicyDirectory = in.Directory
			definition := LeafDefinition{Store: store, Directory: in.Directory, Config: w.Config, Repository: w.Repository, Execution: func(request Request) (value.Map, error) {
				return w.ExecutionIdentity(request, "offline-development-implementation-v1"), nil
			}}
			if f.bound {
				definition.Refresh = r.RefreshConsumedContext
			}
			e.Worker = &ManagedWorker{Store: store, Worker: w, Spec: func(ctx context.Context, request Request) (value.Map, error) {
				// This backend executes in memory. Capture its immutable runtime
				// resource on every preparation, just as continuationCapture does.
				return definition.spec(ctx, request, filepath.Join(f.runtime, ".universal-runtime"))
			}, Start: tasks.StartOptions{Run: id, Cycle: id}, Recovery: &RecoveryState{}}
			if in.LinkedPR != "" {
				originalStore, err := tasks.NewImplementationStore(f.loc, w.Repository, "", in.Directory)
				if err != nil {
					return nil, err
				}
				originalDefinition := definition
				originalDefinition.Store = originalStore
				original := *e.Worker.(*ManagedWorker)
				original.Store = originalStore
				original.Spec = func(ctx context.Context, request Request) (value.Map, error) {
					return originalDefinition.spec(ctx, request, filepath.Join(f.runtime, ".universal-runtime"))
				}
				e.Worker.(*ManagedWorker).OriginalComparisons = &original
			}
			w.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
				if request.implementation != nil {
					request.implementation.fault = f.implementationFault
				}
				return r.RepositoryToolsContext(ctx, request.Role == "implementation", request)
			}
		}
		f.last = r
		if f.runtimeSetup != nil {
			if err := f.runtimeSetup(r); err != nil {
				return nil, err
			}
		}
		if f.beforeDevelop != nil {
			f.beforeDevelop(r)
		}
		f.last = r
		if f.sibling {
			if _, err = e.execute(ctx, Request{ID: id + "/unrelated", Invocation: config.Invocation{Instructions: "independent bounded analysis"}, Role: "reviewer"}, nil); err != nil {
				return nil, err
			}
		}
		out, runErr := r.Develop(ctx, Request{ID: id, Invocation: config.Invocation{Skill: config.DevelopSkill, Instructions: in.Request, Agent: in.Agent}, Inputs: in.Inputs, Validation: in.Validation, ValidationProfile: in.SelectedValidation, DecisionPolicies: in.SelectedPolicies}, func(ctx context.Context) (value.Map, error) {
			return plugin.CurrentDevelopment(ctx, f.loc, id, f.api())
		})
		f.lastDevelop = out
		if f.afterDevelop != nil {
			if err := f.afterDevelop(r, out); err != nil {
				return nil, errors.Join(runErr, err)
			}
		}
		raw, _ := json.Marshal(out)
		if runErr == nil && out.Complete {
			err = control.FinishRun(context.WithoutCancel(ctx), "succeeded", raw)
		} else {
			err = control.Transition(context.WithoutCancel(ctx), "blocked")
		}
		if err != nil {
			return nil, errors.Join(runErr, err)
		}
		result, _ := value.Object(raw)
		return result, runErr
	}
	return m
}
func (f *issueAlternativeFixture) run(c *tasks.Continuation) (value.Map, error) {
	f.t.Helper()
	m := f.manager()
	defer closeIssueAlternativeManager(f.t, m)
	return f.runWithManager(m, c)
}

func (f *issueAlternativeFixture) runWithManager(m *plugin.Manager, c *tasks.Continuation) (value.Map, error) {
	f.t.Helper()
	var accepted value.Map
	var err error
	if c == nil {
		request, issue := "Implement https://github.com/o/r/issues/7. Ask before implementation changes.", "https://github.com/o/r/issues/7"
		if f.originless {
			request, issue = "Repair parser. Ask before implementation changes.", ""
		}
		if f.requestText != "" {
			request = f.requestText
		}
		policy := policies.Policy{ID: "implementation", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}}, Interpretation: "structured"}
		if f.policy != nil {
			policy = *f.policy
		}
		validation := f.validation
		if validation == nil {
			validation = &config.ValidationOptions{BroadLocation: "ci", Constraints: []string{"no_local_broad"}}
		}
		inputs := value.Map{"large": json.Number("9007199254740993")}
		if f.minimalInputs {
			inputs = value.Map{}
		}
		accepted, err = m.Start(context.Background(), plugin.Input{Skill: config.DevelopSkill, Request: request, Directory: f.dir, ManagedWorkspace: f.implement, Inputs: value.Merge(inputs, f.inputs), Validation: validation, DecisionPolicies: &policies.Admission{Policies: append([]policies.Policy{policy}, f.additionalPolicies...)}, Development: &plugin.DevelopmentOptions{Issue: issue, LinkPR: true, ManageReadiness: f.manageReadiness, InitialPublication: f.publication}})
	} else {
		accepted, err = m.Resume(context.Background(), f.id, *c)
	}
	if err != nil {
		return nil, fmt.Errorf("fixture workflow admission: %w", err)
	}
	// One test monitor covers retirement and validated status. It does not
	// change the admitted controller/native budgets or Start/Resume contexts.
	observationTimeout := f.observationTimeout
	if observationTimeout == 0 {
		observationTimeout = 45 * time.Second
	}
	if raceProfile {
		// Match the instrumented feedback fixture and leave time for shutdown.
		observationTimeout = max(observationTimeout, feedbackObservationLimit)
		if deadline, ok := f.t.Deadline(); ok {
			observationTimeout = min(observationTimeout, time.Until(deadline)-5*time.Second)
		}
	}
	ctx, cancel := context.WithTimeout(f.t.Context(), observationTimeout)
	defer cancel()
	// Wait for the accepted generation to save its result and release ownership
	// before status validation can compete with its decision-policy transaction.
	id := value.String(accepted["id"])
	control, err := tasks.OpenWorkflow(f.loc, id, "")
	if err != nil {
		return nil, fmt.Errorf("fixture workflow control: %w", err)
	}
	unlock, err := storage.Lock(ctx, filepath.Join(control.Root, ".lock"))
	if err != nil {
		return nil, fmt.Errorf("fixture workflow retirement: %w", err)
	}
	unlock()
	status, err := m.StatusContext(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("fixture retained status: %w", err)
	}
	if status["state"] == "queued" || status["state"] == "running" {
		return nil, fmt.Errorf("fixture workflow still active after retirement: %v", status["state"])
	}
	return status, nil
}

func TestIssueAlternativesControllerVerifiedPrerequisiteAndRestart(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if status["state"] != "blocked" || report["prerequisite"] != "implementation" || report["implementation_prerequisite_verified"] != true {
		t.Fatal(status)
	}
	before, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	assessmentRow := value.Obj(value.Obj(before["tasks"])[f.id+"/issue-alternatives/assessment"])
	immutableBefore, err := f.last.Engine.Lifecycle.Outcome(assessmentRow)
	if err != nil {
		t.Fatal(err)
	}
	original := value.Clone(status["development"])
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/assessment"] != 1 || f.calls[f.id+"/issue-alternatives/selection-0"] != 1 {
		t.Fatal(status, err, f.calls)
	}
	if !value.Equal(status["development"], original) {
		t.Fatal("original admission changed")
	}
	m := f.manager()
	linked, err := m.LinkDevelopmentPR(context.Background(), f.id, "https://github.com/o/r/pull/9")
	m.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	history, err := r.DevelopmentAlternatives(context.Background())
	if err != nil || value.Obj(history["origin"])["request"] != f.id || !value.Equal(value.Obj(history["proof"])["choices"], value.Map{"whole": "a"}) {
		t.Fatal(history, err)
	}
	if linked["pr"] != "" || !value.Equal(linked["development"], original) {
		t.Fatal("PR link rewrote original")
	}
	after, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	immutableAfter, err := f.last.Engine.Lifecycle.Outcome(assessmentRow)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(immutableBefore, immutableAfter) || !value.Equal(before["tasks"], after["tasks"]) {
		t.Fatal("reopen migrated native originals or renewed task allowances")
	}
	var exact Outcome
	if err = decodeOutcome(immutableAfter, &exact); err != nil {
		t.Fatal(err)
	}
	weight := value.Obj(value.Obj(value.List(exact.Report["rubrics"])[0])["weights"])["quality"]
	if _, ok := weight.(json.Number); !ok || weight != json.Number("100") {
		t.Fatal("retained rubric weight lost integer fidelity", weight)
	}
	if !value.Equal(before["go_issue_alternatives"], after["go_issue_alternatives"]) {
		t.Fatal("restart/link changed original choices")
	}
	// The actual ownership router delivers the linked evidence to iteration's
	// semantic child. No detached proof loader substitutes for this boundary.
	var delivered value.Map
	r.API = f.api()
	r.Engine = &Engine{Config: config.Loader{Locations: f.loc}, Repository: r.Repository, Worker: workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		delivered = value.Obj(child.Inputs["development_alternatives"])
		return Outcome{ID: child.ID, Complete: true, Report: value.Map{"complete": true}}, nil
	})}
	out, err := r.route(context.Background(), Request{ID: tasks.ID(), Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": value.Map{"skill": "dk-workflows:dk-commit-message"}}}}})
	if err != nil || !out.Complete || !value.Equal(delivered, history) {
		t.Fatal("iteration lost original alternatives", out, err, delivered)
	}
	// Before a supported edit controller exists, an enabled bounded implementation
	// assignment can pass the prerequisite and execute with read-only tools.
	ctx := context.Background()
	control := f.last.Engine.Lifecycle
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(ctx, value.String(after["identity"])); err != nil {
		t.Fatal(err)
	}
	implementation := Request{ID: f.id + "/implementation", Invocation: config.Invocation{Instructions: "bounded implementation analysis"}, Role: "implementation"}
	without := *f.last.Engine
	without.DevelopmentGate = nil
	if _, err = without.prepareLeaf(ctx, implementation); err == nil {
		t.Fatal("missing Go gate allowed bypass")
	}
	out, err = f.last.Engine.execute(ctx, implementation, nil)
	if err != nil || !out.Complete || f.calls[implementation.ID] != 1 {
		t.Fatal("verified prerequisite did not release enabled assignment", out, err, f.calls)
	}
	control.Transition(ctx, "blocked")
	f.body += "\n- [ ] Additional behavior"
	if _, err = r.DevelopmentAlternatives(ctx); err == nil {
		t.Fatal("actual PR consumption accepted changed issue requirements")
	}
}

func TestIssueAlternativesOriginlessLinkAndUncertainReceipt(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.originless = true
	if _, err := tasks.Git(context.Background(), f.dir, "remote", "remove", "origin"); err != nil {
		t.Fatal(err)
	}
	status, err := f.run(nil)
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	original := value.Clone(status["development"])
	policiesBefore := value.Clone(status["decision_policies"])
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/9", f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BindDevelopment(context.Background(), f.id, value.String(value.Obj(original)["repository"])); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	if _, err = r.DevelopmentAlternatives(context.Background()); err == nil {
		t.Fatal("pending local association intent granted iteration access")
	}
	m := f.manager()
	linked, err := m.LinkDevelopmentPRToRepository(context.Background(), f.id, r.PR, r.Repository)
	m.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	history, err := r.DevelopmentAlternatives(context.Background())
	if err != nil || value.Obj(history["origin"])["repository"] != value.Obj(original)["repository"] {
		t.Fatal(history, err)
	}
	if !value.Equal(linked["development"], original) {
		t.Fatal("originless proof association rewrote admission")
	}
	m = f.manager()
	after, err := m.StatusContext(context.Background(), f.id)
	m.Close(context.Background())
	if err != nil || !value.Equal(after["decision_policies"], policiesBefore) {
		t.Fatal("originless association changed original policy authority", after, err)
	}
}

func TestIssueAlternativesBoundRuntimePreservesRepositoryPreparation(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.bound = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status)
	}
	prepared := f.observed[f.id+"/issue-alternatives/assessment"]
	if value.Obj(prepared["inputs"])["repository_decisions"] == nil {
		t.Fatal("bound runtime bypassed repository preparation", prepared)
	}
	parameters := value.Obj(value.Obj(prepared["inputs"])["parameters"])
	if parameters["large"] != json.Number("9007199254740993") || prepared["decision_policy_profile"] == nil || value.Obj(prepared["validation_profile"])["broad_location"] != "ci" {
		t.Fatal("bound assignment lost structured parameters or original authority", prepared)
	}
	if status, err = f.run(&tasks.Continuation{}); err != nil || f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
		t.Fatal("prepared restart repeated assessment", status, err, f.calls)
	}
}

func TestIssueAlternativesAutomaticUncertaintyDoesNotPrompt(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.mode = "automatic"
	f.pending = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "selection" || report["question"] != nil || status["alternatives_questions"] != nil || report["implementation_prerequisite_verified"] == true {
		t.Fatal("automatic uncertainty prompted or released implementation", status)
	}
}

func TestIssueAlternativesControllerSourcedSelectionAndApplicableReuse(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.mode = "manual"
	f.sibling = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	q := value.Obj(report["question"])
	if q["id"] == nil || report["prerequisite"] != "selection" {
		t.Fatal(status)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/selection-0"] != 1 {
		t.Fatal(status, err)
	}
	m := f.manager()
	if _, err = m.Answer(context.Background(), f.id, policies.Answer{Question: value.String(q["id"]), Governing: "stale", Statement: "Select b", Interpretation: "b"}); err == nil {
		t.Fatal("stale human source became authority")
	}
	var wire bytes.Buffer
	messages := []value.Map{{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": value.Map{"protocolVersion": "2025-03-26", "capabilities": value.Map{}, "clientInfo": value.Map{"name": "offline", "version": "1"}}}, {"jsonrpc": "2.0", "method": "notifications/initialized"}, {"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": value.Map{"name": "answer_workflow", "arguments": value.Map{"id": f.id, "question": q["id"], "governing": q["governing"], "statement": "Select b for the parser", "interpretation": "b"}}}}
	for _, message := range messages {
		json.NewEncoder(&wire).Encode(message)
	}
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer inputReader.Close()
	defer inputWriter.Close()
	defer outputReader.Close()
	defer outputWriter.Close()
	done := make(chan error, 1)
	go func() { done <- plugin.Serve(ctx, inputReader, outputWriter, m) }()
	wrote := make(chan error, 1)
	go func() { _, err := inputWriter.Write(wire.Bytes()); wrote <- err }()
	decoder := json.NewDecoder(outputReader)
	for {
		var message value.Map
		if err = decoder.Decode(&message); err != nil {
			t.Fatal(err)
		}
		if value.Int(message["id"]) == 2 {
			if value.Obj(message["result"])["isError"] != false {
				t.Fatal("MCP did not retain sourced choice", message)
			}
			break
		}
	}
	inputWriter.Close()
	if err = <-wrote; err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/resolution-0"] != 1 {
		t.Fatal("applicable source repeated", status, err, f.calls)
	}
	f.body += "\n- [ ] Handle overflow"
	status, err = f.run(&tasks.Continuation{})
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true {
		t.Fatal("stale requirements released implementation", status, err)
	}
	status, err = f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(err)
	}
	report = value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "selection" || value.Obj(report["question"])["id"] == q["id"] {
		t.Fatal("changed requirement silently reused settled choice", status)
	}
	control, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	row := value.Obj(value.Obj(control["tasks"])[f.id+"/issue-alternatives/assessment"])
	if value.Int(row["retries"]) != 1 || len(value.List(row["attempts"])) == 0 {
		t.Fatal("reassessment reset budget/history", row)
	}
	if f.calls[f.id+"/unrelated"] != 1 {
		t.Fatal("refresh/choice repeated independent sibling", f.calls)
	}
}

func TestIssueAlternativesInterruptedAndDamagedEvidenceNeverReplay(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"interrupted", "missing native"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			if _, err := f.run(nil); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.last.Engine.Lifecycle.Root, "control.json")
			control, _ := storage.Read(path)
			row := value.Obj(value.Obj(control["tasks"])[f.id+"/issue-alternatives/comparison-0"])
			if kind == "interrupted" {
				row["state"] = "running"
				delete(row, "result")
				if err := storage.Write(path, control); err != nil {
					t.Fatal(err)
				}
			} else {
				raw, err := f.last.Engine.Lifecycle.Outcome(row)
				if err != nil {
					t.Fatal(err)
				}
				var out Outcome
				if err = decodeOutcome(raw, &out); err != nil {
					t.Fatal(err)
				}
				root, _ := f.loc.Path("tasks")
				if err = os.Remove(filepath.Join(root, "native-results", value.String(out.NativeEvidence["file"]))); err != nil {
					t.Fatal(err)
				}
			}
			status, err := f.run(&tasks.Continuation{Retry: true})
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true || f.calls[f.id+"/issue-alternatives/assessment"] != 1 || f.calls[f.id+"/issue-alternatives/comparison-0"] != 1 {
				t.Fatal("uncertain/damaged prerequisite replayed or released work", status, f.calls)
			}
		})
	}
}

func TestIssueAlternativesControllerFailuresAndImplementationBypass(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"/assessment", "/comparison-0", "/selection-0"} {
		t.Run(failed, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.fail = failed
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true {
				t.Fatal(status)
			}
			if err = f.last.RequireDevelopmentAlternatives(context.Background(), f.id, "forged"); err == nil {
				t.Fatal("incomplete prerequisite admitted implementation")
			}
			_, err = f.last.Engine.prepareLeaf(context.Background(), Request{ID: f.id + "/implementation", Invocation: config.Invocation{Instructions: "implement"}, Role: "implementation"})
			if err == nil {
				t.Fatal("direct implementation bypass admitted")
			}
			_, err = f.last.Engine.prepareLeaf(context.Background(), Request{ID: f.id + "/coding", Invocation: config.Invocation{Instructions: "implement"}, Role: "coding"})
			if err == nil {
				t.Fatal("coding responsibility bypassed alternatives")
			}

			if failed != "/assessment" && f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestIssueAlternativesRequirementMovementStopsDependents(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.move = "/assessment"
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true || f.calls[f.id+"/issue-alternatives/comparison-0"] != 0 {
		t.Fatal("moving requirements released dependent comparison", status, f.calls)
	}
	if !strings.Contains(value.String(status["error"]), "requirements changed during alternatives stage") {
		t.Fatal(status)
	}
}

func issueAlternativesReport(status value.Map) value.Map {
	return value.Obj(value.Obj(status["result"])["report"])
}
func (f *issueAlternativeFixture) answer(q value.Map, choice string) {
	f.t.Helper()
	m := f.manager()
	defer closeIssueAlternativeManager(f.t, m)
	if _, err := m.Answer(context.Background(), f.id, policies.Answer{Question: value.String(q["id"]), Governing: value.String(q["governing"]), Statement: "Select " + choice + " for this evaluated design", Interpretation: choice}); err != nil {
		f.t.Fatal(err)
	}
}

func TestIssueAlternativesReusedIDCannotReplaceHumanSettledDesign(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.pending, f.sibling = true, true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	q := value.Obj(issueAlternativesReport(status)["question"])
	f.answer(q, "a")
	status, err = f.run(&tasks.Continuation{})
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	prior, err := f.last.developmentProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	original, err := f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(prior["stages"])["comparison-0"])["result"]})
	if err != nil {
		t.Fatal(err)
	}
	f.pending = false
	f.body += "\n- [ ] Support streaming input"
	f.designA = "Replace the settled parser with a streaming state machine"
	status, err = f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(err)
	}
	report := issueAlternativesReport(status)
	freshQ := value.Obj(report["question"])
	if report["prerequisite"] != "selection" || report["implementation_prerequisite_verified"] == true || freshQ["id"] == q["id"] || freshQ["previous"] != "a" || freshQ["previous_proof"] != value.MustDigest(prior) {
		t.Fatal("reused local ID silently replaced human-settled design", status)
	}
	if f.calls[f.id+"/unrelated"] != 1 {
		t.Fatal("affected refresh repeated independent sibling", f.calls)
	}
	retained, err := f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(prior["stages"])["comparison-0"])["result"]})
	if err != nil || !bytes.Equal(original, retained) {
		t.Fatal("reassessment changed immutable comparison", err)
	}
	control, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	row := value.Obj(value.Obj(control["tasks"])[f.id+"/issue-alternatives/comparison-0"])
	if value.Int(row["retries"]) != 1 || len(value.List(row["attempts"])) == 0 {
		t.Fatal("design reassessment lost consumed allowance/history", row)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || value.Obj(issueAlternativesReport(status)["question"])["id"] != freshQ["id"] || f.calls[f.id+"/issue-alternatives/comparison-0"] != 2 {
		t.Fatal("partial refresh lost prior authority or repeated analysis", status, err, f.calls)
	}
	var oldOutcome Outcome
	if err = decodeOutcome(original, &oldOutcome); err != nil {
		t.Fatal(err)
	}
	root, _ := f.loc.Path("tasks")
	if err = os.Remove(filepath.Join(root, "native-results", value.String(oldOutcome.NativeEvidence["file"]))); err != nil {
		t.Fatal(err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] == true || !strings.Contains(value.String(status["error"]), "no such file") || f.calls[f.id+"/issue-alternatives/comparison-0"] != 2 {
		t.Fatal("missing historical original manufactured continuity or replayed", status, err, f.calls)
	}
}

func TestIssueAlternativesSourceRefreshBindsActualPreviousAutomaticChoice(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	path := filepath.Join(f.dir, "parser.go")
	if err := os.WriteFile(path, []byte("package parser\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "parser.go"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "source fixture"}} {
		if _, err := tasks.Git(context.Background(), f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	prior, err := f.last.developmentProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(value.Obj(prior["question_previous"])) != 0 {
		t.Fatal("fixture did not start with automatic choice", prior)
	}
	if err = os.WriteFile(path, []byte("package parser\n// refreshed implementation evidence\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.winner = "b"
	status, err = f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(err)
	}
	q := value.Obj(issueAlternativesReport(status)["question"])
	if q["previous"] != "a" || q["previous_proof"] != value.MustDigest(prior) || q["requirements"] != prior["requirements"] {
		t.Fatal("same requirements refresh lost previous settled choice binding", status)
	}
	f.answer(q, "b")
	status, err = f.run(&tasks.Continuation{})
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	settled, _ := f.last.developmentProof(context.Background())
	status, err = f.run(&tasks.Continuation{})
	reused, _ := f.last.developmentProof(context.Background())
	if err != nil || !value.Equal(settled, reused) || value.Obj(value.Obj(reused["sources"])["whole"])["question"] != q["id"] || f.calls[f.id+"/issue-alternatives/resolution-0"] != 1 {
		t.Fatal("applicable answer lost original previous binding or replayed", status, err)
	}
}

func TestIssueAlternativesSavedModelReachesBoundSemanticSDK(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.bound, f.savedModel = true, "gpt-saved-alternatives"
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	for _, name := range []string{"assessment", "comparison-0", "selection-0"} {
		if f.preparedModels[f.id+"/issue-alternatives/"+name] != f.savedModel {
			t.Fatal("saved explicit model did not reach actual SDK", f.preparedModels)
		}
	}
	original, err := plugin.RetainedDevelopment(f.loc, f.id)
	if err != nil || len(original.Agent) != 0 {
		t.Fatal("saved stage model rewrote original invocation authority", original, err)
	}
}

func TestDevelopmentAlternativesRuntimeLocationsFallbackIsOnlyForUnset(t *testing.T) {
	t.Parallel()
	good := storage.Locations{Home: t.TempDir()}
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: good}}, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: t.TempDir()}
	if proof, err := r.DevelopmentAlternatives(context.Background()); err != nil || proof != nil {
		t.Fatal("unset runtime did not use configured engine locations", proof, err)
	}
	r.Locations = storage.Locations{Home: good.Home, Env: func(key string) string {
		if key == "XDG_STATE_HOME" {
			return "relative"
		}
		return ""
	}}
	if _, err := r.DevelopmentAlternatives(context.Background()); err == nil || !strings.Contains(err.Error(), "XDG_STATE_HOME must be absolute") {
		t.Fatal("malformed explicit runtime locations silently fell back", err)
	}
}

func TestIssueAlternativesScopedAutomaticChoicesReuseTheirOriginalDesignEvidence(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.multiscope = true
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	before, _ := f.last.developmentProof(context.Background())
	status, err = f.run(&tasks.Continuation{})
	after, _ := f.last.developmentProof(context.Background())
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true || !value.Equal(before, after) {
		t.Fatal("unchanged scoped designs lost applicable automatic choice", status, err)
	}
	for _, name := range []string{"assessment", "comparison-0", "comparison-1", "selection-0", "selection-1"} {
		if f.calls[f.id+"/issue-alternatives/"+name] != 1 {
			t.Fatal("unchanged scoped evidence repeated", f.calls)
		}
	}
}

func TestIssueAlternativesCrossRubricDesignIdentityAndIndependentConsumption(t *testing.T) {
	t.Parallel()
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%v", conflict), func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.multiscope, f.scopeConflict = true, conflict
			if !conflict {
				f.secondaryID = "x"
			}
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			report := issueAlternativesReport(status)
			if !conflict {
				if report["implementation_prerequisite_verified"] != true || !value.Equal(value.Obj(report["alternatives"])["choices"], value.Map{"whole": "a", "secondary": "x"}) {
					t.Fatal("same design with independent local labels blocked", status)
				}
				status, err = f.run(&tasks.Continuation{})
				if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true || f.calls[f.id+"/issue-alternatives/comparison-1"] != 1 {
					t.Fatal("compatible independent labels lost restart reuse", status, err)
				}
			} else {
				if report["implementation_prerequisite_verified"] == true || report["prerequisite"] != "selection" || !strings.Contains(value.String(report["reason"]), "designs conflict") {
					t.Fatal("same local label concealed incompatible designs", status)
				}
				// Reconstruct a legacy-shaped proof from actual valid native outcomes.
				// The independent consumer must reject it even if a producer retained it.
				control, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
				proof := value.Map{"version": 1, "request": f.id, "requirements": value.MustDigest(plugin.RequirementEvidence(*mustRetainedDevelopment(t, f).SelectedDevelopment)), "stages": value.Map{}, "choices": value.Map{"whole": "a", "secondary": "a"}, "sources": value.Map{}, "question_previous": value.Map{}, "selection_policy": value.Map{"mode": "semi-manual", "enabled": true, "min_score_gap": 5}}
				for _, name := range []string{"assessment", "comparison-0", "comparison-1", "selection-0", "selection-1"} {
					id := f.id + "/issue-alternatives/" + name
					row := value.Obj(value.Obj(control["tasks"])[id])
					raw, e := f.last.Engine.Lifecycle.Outcome(row)
					if e != nil {
						t.Fatal(e)
					}
					var out Outcome
					if e = decodeOutcome(raw, &out); e != nil {
						t.Fatal(e)
					}
					value.Obj(proof["stages"])[name] = value.Map{"task": id, "result": row["result"], "report": value.MustDigest(out.Report)}
				}
				if err = f.last.retainDevelopmentProof(context.Background(), proof); err != nil {
					t.Fatal(err)
				}
				if err = f.last.RequireDevelopmentAlternatives(context.Background(), f.id, value.String(proof["requirements"])); err == nil || !strings.Contains(err.Error(), "designs conflict") {
					t.Fatal("independent gate accepted incompatible native-backed proof", err)
				}
			}
			m := f.manager()
			_, err = m.LinkDevelopmentPR(context.Background(), f.id, "https://github.com/o/r/pull/9")
			if err != nil {
				t.Fatal(err)
			}
			r := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
			_, err = r.DevelopmentAlternatives(context.Background())
			if conflict && (err == nil || !strings.Contains(err.Error(), "designs conflict")) || !conflict && err != nil {
				t.Fatal("actual PR proof consumer disagreed on material identity", err)
			}
		})
	}
}
func mustRetainedDevelopment(t *testing.T, f *issueAlternativeFixture) plugin.Input {
	t.Helper()
	in, err := plugin.RetainedDevelopmentAuthority(context.Background(), f.loc, f.id)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestIssueAlternativesManagerCleanupOnEarlyAssertionFailure(t *testing.T) {
	if root := os.Getenv("DK_ALTERNATIVES_EARLY_FAILURE"); root != "" {
		f := newIssueAlternativeFixture(t)
		f.closed = make(chan error, 1)
		t.Cleanup(func() {
			select {
			case err := <-f.closed:
				if err == nil {
					if e := os.WriteFile(filepath.Join(root, "joined"), []byte("manager closed and loop joined"), 0600); e != nil {
						t.Error(e)
					}
				} else {
					t.Error(err)
				}
			default:
				t.Error("manager cleanup did not run before failure marker")
			}
		})
		_ = f.manager()
		t.Fatal("intentional stale-answer assertion before Serve")
	}
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIssueAlternativesManagerCleanupOnEarlyAssertionFailure$", "-test.timeout=9s")
	child.Env = append(os.Environ(), "DK_ALTERNATIVES_EARLY_FAILURE="+root)
	child.WaitDelay = time.Second
	output, err := child.CombinedOutput()
	if err == nil || ctx.Err() != nil || !strings.Contains(string(output), "intentional stale-answer assertion before Serve") {
		t.Fatal("failure fixture did not reach intended assertion", err, string(output))
	}
	marker, err := os.ReadFile(filepath.Join(root, "joined"))
	if err != nil || string(marker) != "manager closed and loop joined" {
		t.Fatal("early assertion did not close and join manager", err, string(output))
	}
}

func closeIssueAlternativeManager(t *testing.T, m *plugin.Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Close(ctx); err != nil {
		t.Errorf("fixture manager shutdown: %v", err)
	}
}
