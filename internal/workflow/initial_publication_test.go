package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type initialFixture struct {
	ci                                    func(string) ([]any, []any, []any)
	readMutation                          func(value.Map) error
	postMutation                          func(value.Map) error
	apiMutation                           func(string, string) error
	f                                     *issueAlternativeFixture
	remote                                string
	created                               value.Map
	creates                               int
	lost, deny, unavailable, hideResponse bool
	mutate                                func(value.Map) error
}

// Each component owns its checkout and stores. Go's -parallel flag is the
// suite-wide capacity bound; unrelated fixtures do not share an admission lock.
func newInitialFixture(t *testing.T) *initialFixture {
	t.Helper()
	f := newIssueAlternativeFixture(t)
	// First publication now also observes the selected post-draft iteration.
	f.observationTimeout = 60 * time.Second
	f.implement = true
	f.bound = true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{{Kind: "add", Path: "first.go", Content: "package first\n", Mode: 0644}}
	f.publication = &plugin.InitialPublication{Version: 1, Base: "main", Title: "Fix parser", Body: "Fixes #7\n"}
	remote := filepath.Join(t.TempDir(), "remote.git")
	if _, err := tasks.Git(context.Background(), f.dir, "clone", "--quiet", "--bare", f.dir, remote); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(context.Background(), f.dir, "config", "extensions.worktreeConfig", "true"); err != nil {
		t.Fatal(err)
	}
	f.runtimeSetup = func(r *Runtime) error {
		_, err := tasks.Git(context.Background(), r.Directory, "config", "--worktree", "url.file://"+remote+".insteadOf", "https://github.com/o/r.git")
		return err
	}
	x := &initialFixture{f: f, remote: remote}
	bindInitialFixture(x, f.api())
	return x
}
func bindInitialFixture(x *initialFixture, base github.API) {
	f, remote := x.f, x.remote
	f.apiOverride = func() github.API {
		return issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if x.apiMutation != nil {
				if err := x.apiMutation(method, path); err != nil {
					return nil, err
				}
			}
			if f.iterationOptions != nil {
				if method == "POST" && path == "graphql" && strings.Contains(value.String(body["query"]), "requiredStatusChecks") {
					return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil}}}}, nil
				}
				if method == "GET" && strings.HasPrefix(path, "repos/o/r/rules/branches/main?") {
					return []any{}, nil
				}
				if method == "GET" && (strings.HasPrefix(path, "repos/o/r/commits/") || strings.HasPrefix(path, "repos/o/r/actions/runs")) {
					head, err := gitstate.Resolve(ctx, remote, "refs/heads/dk-workflows/"+f.id, "commit")
					if err != nil {
						return nil, err
					}
					checks := []any{value.Map{"id": 1, "head_sha": head, "name": "fixture", "status": "completed", "conclusion": "success", "app": value.Map{"slug": "fixture", "id": 7}}}
					runs, jobs := []any{}, []any{}
					if x.ci != nil {
						checks, runs, jobs = x.ci(head)
					}
					switch {
					case strings.Contains(path, "/check-runs?"):
						return value.Map{"total_count": len(checks), "check_runs": checks}, nil
					case strings.Contains(path, "/status?"):
						return value.Map{"total_count": 0, "statuses": []any{}}, nil
					case strings.Contains(path, "/jobs?"):
						return value.Map{"total_count": len(jobs), "jobs": jobs}, nil
					case strings.Contains(path, "/actions/runs?"):
						return value.Map{"total_count": len(runs), "workflow_runs": runs}, nil
					}
				}
				if method == "GET" && (strings.HasPrefix(path, "repos/o/r/issues/9/comments?") || strings.HasPrefix(path, "repos/o/r/pulls/9/reviews?") || strings.HasPrefix(path, "repos/o/r/pulls/9/comments?")) {
					return []any{}, nil
				}
				if method == "POST" && path == "graphql" {
					head, err := gitstate.Resolve(ctx, remote, "refs/heads/dk-workflows/"+f.id, "commit")
					if err != nil {
						return nil, err
					}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": "https://github.com/o/r/pull/9", "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false, "endCursor": nil}}}}}}, nil
				}
			}
			if method == "POST" && path == "repos/o/r/pulls" {
				x.creates++
				head, err := gitstate.Resolve(ctx, remote, "refs/heads/dk-workflows/"+f.id, "commit")
				if err != nil {
					return nil, err
				}
				x.created = value.Map{"id": 91, "number": 9, "html_url": "https://github.com/o/r/pull/9", "state": "open", "merged": false, "draft": true, "title": body["title"], "body": body["body"], "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "dk-workflows/" + f.id, "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": f.tip, "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
				if x.mutate != nil {
					if err := x.mutate(x.created); err != nil {
						return nil, err
					}
				}
				result := value.Clone(x.created)
				if x.postMutation != nil {
					if err := x.postMutation(value.Obj(result)); err != nil {
						return nil, err
					}
				}
				if x.hideResponse {
					result = nil
				}
				if x.lost {
					return result, errors.New("response lost after original API effect")
				}
				return result, nil
			}
			if method != "GET" {
				return nil, fmt.Errorf("unexpected mutation %s %s", method, path)
			}
			if x.unavailable && strings.HasPrefix(path, "repos/o/r/pulls/") {
				return nil, errors.New("API readback unavailable")
			}
			if path == "repos/o/r" && x.deny {
				return value.Map{"default_branch": "main", "permissions": value.Map{"push": false}}, nil
			}
			if path == "repos/o/r/pulls/9" && x.created != nil {
				result := value.Clone(x.created).(value.Map)
				head, err := gitstate.Resolve(ctx, remote, "refs/heads/dk-workflows/"+f.id, "commit")
				if err != nil {
					return nil, err
				}
				value.Obj(result["head"])["sha"] = head
				if x.readMutation != nil {
					if err := x.readMutation(result); err != nil {
						return nil, err
					}
				}
				return result, nil
			}
			if strings.HasPrefix(path, "repos/O/R/git/ref/heads/") {
				path = strings.Replace(path, "repos/O/R/", "repos/o/r/", 1)
			}
			if strings.HasPrefix(path, "repos/o/r/git/ref/heads/") {
				ref, err := url.PathUnescape(strings.TrimPrefix(path, "repos/o/r/git/ref/heads/"))
				if err != nil {
					return nil, err
				}
				head, err := gitstate.Resolve(ctx, remote, "refs/heads/"+ref, "commit")
				if err != nil {
					return nil, err
				}
				return value.Map{"object": value.Map{"sha": head}}, nil
			}
			if strings.HasPrefix(path, "repos/o/r/pulls?state=all") {
				if x.created != nil {
					return []any{value.Clone(x.created)}, nil
				}
				return []any{}, nil
			}
			return base.Call(ctx, method, path, body)
		})
	}
}
func initialReport(status value.Map) value.Map {
	return value.Obj(value.Obj(value.Obj(status["result"])["report"])["initial_publication"])
}
func (x *initialFixture) implementationStore(t *testing.T) *tasks.Store {
	t.Helper()
	s, err := tasks.NewImplementationStore(x.f.loc, "github.com/o/r", "", x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func (x *initialFixture) operations(t *testing.T) []value.Map {
	t.Helper()
	j, err := publication.New(x.f.loc, x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := j.Operations(initialTarget("github.com/o/r", x.f.id))
	if err != nil {
		t.Fatal(err)
	}
	return ops
}
func TestInitialPublicationControllerExactDraftAndRestart(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.mutate = func(raw value.Map) error {
		raw["html_url"] = "https://github.com/O/R/pull/9"
		for _, ref := range []string{"head", "base"} {
			value.Obj(value.Obj(raw[ref])["repo"])["full_name"] = "O/R"
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || initialReport(status)["initial_publication_complete"] != true {
		t.Fatal(status, err)
	}
	if status["pr"] != "" || value.Obj(status["development_pr"])["url"] != "https://github.com/o/r/pull/9" || initialReport(status)["ready"] != false || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "iteration" {
		t.Fatal(status)
	}
	// Initial implementation originals remain in their original pre-PR store;
	// subsequent PR tasks have a distinct subject without moving those entries.
	implementationStore := x.implementationStore(t)
	before, _ := implementationStore.Read()
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] != true {
			t.Fatal(status, err)
		}
	}
	after, _ := implementationStore.Read()
	if x.creates != 1 || len(x.operations(t)) != 2 || !value.Equal(before, after) || x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 {
		t.Fatal("publication replayed original work", x.creates, x.f.calls)
	}
}

func TestInitialPublicationTerminalObservationWindowsRetainStop(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"receipt", "association", "second-ref"} {
		states := []string{"closed", "merged", "deleted", "deleted-late"}
		if window == "second-ref" {
			states = []string{"deleted"}
		}
		for _, state := range states {
			t.Run(window+"/"+state, func(t *testing.T) {
				t.Parallel()
				x := newInitialFixture(t)
				fired := false
				originalHead := ""
				terminal := func(raw value.Map) {
					if strings.HasPrefix(state, "deleted") {
						value.Obj(raw["head"])["repo"] = nil
					} else {
						raw["state"] = "closed"
						raw["merged"] = state == "merged"
					}
				}
				switch window {
				case "receipt":
					reads := 0
					x.readMutation = func(raw value.Map) error {
						reads++
						if state == "deleted-late" && reads < 3 {
							return nil
						}
						fired = true
						terminal(raw)
						terminal(x.created)
						return nil
					}
				case "association":
					x.f.afterDevelop = func(_ *Runtime, out Outcome) error {
						if value.Obj(out.Report["initial_publication"])["initial_publication_complete"] != true {
							return errors.New("association fixture did not reach verified draft")
						}
						if state == "deleted-late" {
							reads := 0
							x.readMutation = func(raw value.Map) error {
								reads++
								if reads < 2 {
									return nil
								}
								fired = true
								terminal(raw)
								terminal(x.created)
								return nil
							}
						} else {
							fired = true
							terminal(x.created)
						}
						return nil
					}
				case "second-ref":
					armed := false
					x.f.beforeDevelop = func(r *Runtime) {
						r.initialPublicationFault = func(phase string) error {
							if phase == "after-native-result" && x.creates == 0 {
								armed = true
							}
							return nil
						}
					}
					x.apiMutation = func(method, path string) error {
						if !armed || fired || method != "GET" || path != "repos/o/r/git/ref/heads/main" {
							return nil
						}
						fired = true
						var err error
						originalHead, err = gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
						if err != nil {
							return err
						}
						_, err = tasks.Git(context.Background(), x.remote, "update-ref", "-d", "refs/heads/dk-workflows/"+x.f.id, originalHead)
						return err
					}
				}
				status, err := x.f.run(nil)
				if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal(status, err)
				}
				if window == "association" && initialReport(status)["reconciliation_required"] != true {
					t.Fatal("association retained false completion", status)
				}
				control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
				if err != nil {
					t.Fatal(err)
				}
				before, err := storage.Read(filepath.Join(control.Root, "control.json"))
				if err != nil {
					t.Fatal(err)
				}
				stop := value.Obj(before["go_initial_publication_stop"])
				code := map[string]string{"closed": "pr_closed", "merged": "pr_merged", "deleted": "branch_deleted"}[strings.TrimSuffix(state, "-late")]
				if stop["code"] != code || stop["request"] != x.f.id {
					t.Fatal("terminal observation lost original stop", stop, status)
				}
				ops, calls, creates := value.Clone(x.operations(t)), value.Clone(x.f.calls), x.creates
				x.f.afterDevelop = nil
				x.f.beforeDevelop = nil
				x.readMutation = nil
				x.apiMutation = nil
				if x.created != nil {
					x.created["state"] = "open"
					x.created["merged"] = false
					value.Obj(x.created["head"])["repo"] = value.Map{"full_name": "o/r"}
				}
				if originalHead != "" {
					if _, err = tasks.Git(context.Background(), x.remote, "update-ref", "refs/heads/dk-workflows/"+x.f.id, originalHead, strings.Repeat("0", 40)); err != nil {
						t.Fatal(err)
					}
				}
				for i := 0; i < 2; i++ {
					status, err = x.f.run(&tasks.Continuation{})
					if err != nil || initialReport(status)["initial_publication_complete"] == true {
						t.Fatal("restoration revived original authority", status, err)
					}
				}
				after, err := storage.Read(filepath.Join(control.Root, "control.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !value.Equal(after["go_initial_publication_stop"], stop) || !value.Equal(after["tasks"], before["tasks"]) || !value.Equal(x.operations(t), ops) || !value.Equal(x.f.calls, calls) || x.creates != creates {
					t.Fatal("stop recovery changed original work or resent publication")
				}
			})
		}
	}
}

func TestInitialPublicationCallbackFailuresRetireManager(t *testing.T) {
	t.Parallel()
	for _, callback := range []string{"setup", "fault", "api", "external-commit"} {
		t.Run(callback, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			marker := "injected original callback failure"
			fired := false
			switch callback {
			case "setup":
				x.f.runtimeSetup = func(*Runtime) error { fired = true; return errors.New(marker) }
			case "fault":
				x.f.beforeDevelop = func(r *Runtime) {
					r.initialPublicationFault = func(string) error { fired = true; return errors.New(marker) }
				}
			case "api":
				x.mutate = func(value.Map) error { fired = true; return errors.New(marker) }
			case "external-commit":
				x.f.beforeDevelop = func(r *Runtime) {
					r.initialPublicationFault = func(string) error {
						fired = true
						_, err := initialExternalCommit(r, "missing-original-parent", "file", "content")
						if err == nil {
							return errors.New("invalid helper parent succeeded")
						}
						return fmt.Errorf("%s: %w", marker, err)
					}
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true || !strings.Contains(value.String(status["error"]), marker) {
				t.Fatal("callback failure escaped normal outcome", status, err)
			}
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{".lock", ".control.lock"} {
				unlock, err := storage.TryLockExisting(filepath.Join(control.Root, name))
				if err != nil {
					t.Fatal("callback failed without retiring worker locks", name, err)
				}
				unlock()
			}
			m := x.f.manager()
			again, err := m.StatusContext(context.Background(), x.f.id)
			closeIssueAlternativeManager(t, m)
			if err != nil || again["state"] != status["state"] || again["error"] != status["error"] {
				t.Fatal("failed outcome not durable after manager join", again, err)
			}
		})
	}
}

func TestInitialPublicationOneShotTerminalAndAncillaryStops(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing-source", "malformed-state", "foreign-id", "unavailable"} {
		t.Run("unknown/"+kind, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			fired := false
			x.readMutation = func(raw value.Map) error {
				if fired {
					return nil
				}
				fired = true
				raw["state"] = "closed"
				switch kind {
				case "missing-source":
					delete(value.Obj(raw["head"]), "repo")
				case "malformed-state":
					raw["merged"] = "false"
				case "foreign-id":
					raw["id"] = 92
				case "unavailable":
					return errors.New("metadata unavailable")
				}
				return nil
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal("unknown observation accepted", status, err)
			}
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			before, err := storage.Read(filepath.Join(control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if before["go_initial_publication_stop"] != nil {
				t.Fatal("unknown observation established terminal stop", before)
			}
			calls := value.Clone(x.f.calls)
			x.readMutation = nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil {
					t.Fatal(err)
				}
			}
			after, err := storage.Read(filepath.Join(control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if after["go_initial_publication_stop"] != nil || x.creates != 1 || !value.Equal(x.f.calls, calls) {
				t.Fatal("unknown recovery changed original calls or terminal authority", status, after)
			}
		})
	}
	for _, window := range []string{"native", "raw", "raw-payload", "target-initial", "target-fresh", "association-target"} {
		for _, state := range []string{"closed", "merged", "deleted"} {
			t.Run(window+"/"+state, func(t *testing.T) {
				t.Parallel()
				x := newInitialFixture(t)
				reads := 0
				fired := false
				armed := window != "association-target"
				terminalRead := 1
				if window == "target-initial" {
					terminalRead = 2
				}
				if window == "target-fresh" {
					terminalRead = 3
				}
				if window == "association-target" {
					x.f.afterDevelop = func(_ *Runtime, out Outcome) error {
						if value.Obj(out.Report["initial_publication"])["initial_publication_complete"] != true {
							return errors.New("association did not reach verified publication")
						}
						armed = true
						reads = 0
						return nil
					}
				}
				mutate := func(raw value.Map) error {
					if !armed {
						return nil
					}
					reads++
					if reads != terminalRead {
						return nil
					}
					fired = true
					switch state {
					case "closed":
						raw["state"] = "closed"
					case "merged":
						raw["state"] = "closed"
						raw["merged"] = true
					case "deleted":
						value.Obj(raw["head"])["repo"] = nil
					}
					if window == "raw-payload" {
						raw["title"] = "simultaneous foreign payload edit"
						raw["body"] = "changed"
					}
					// Only this returned object is terminal. The backing API is already
					// restored for any subsequent metadata observation.
					return nil
				}
				if window == "native" {
					x.postMutation = mutate
				} else {
					x.readMutation = mutate
				}
				x.apiMutation = func(method, path string) error {
					if armed && strings.Contains(window, "target") && method == "GET" && path == "repos/o/r/git/ref/heads/main" && reads == terminalRead {
						return errors.New("ancillary target read unavailable after valid metadata")
					}
					return nil
				}
				status, err := x.f.run(nil)
				if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal("one-shot terminal read was forgotten", status, err)
				}
				control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
				if err != nil {
					t.Fatal(err)
				}
				before, err := storage.Read(filepath.Join(control.Root, "control.json"))
				if err != nil {
					t.Fatal(err)
				}
				stop := value.Obj(before["go_initial_publication_stop"])
				code := map[string]string{"closed": "pr_closed", "merged": "pr_merged", "deleted": "branch_deleted"}[state]
				if stop["code"] != code || stop["request"] != x.f.id {
					t.Fatal("valid original terminal observation did not retain stop", stop, status)
				}
				calls, ops, creates := value.Clone(x.f.calls), value.Clone(x.operations(t)), x.creates
				x.readMutation = nil
				x.apiMutation = nil
				x.f.afterDevelop = nil
				x.postMutation = nil
				for i := 0; i < 2; i++ {
					status, err = x.f.run(&tasks.Continuation{})
					if err != nil || initialReport(status)["initial_publication_complete"] == true {
						t.Fatal("restoration revived original authority", status, err)
					}
				}
				after, err := storage.Read(filepath.Join(control.Root, "control.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !value.Equal(after["tasks"], before["tasks"]) || !value.Equal(after["go_initial_publication_stop"], stop) || !value.Equal(x.f.calls, calls) || !value.Equal(x.operations(t), ops) || x.creates != creates {
					t.Fatal("terminal recovery replayed or changed original work")
				}
			})
		}
	}
}
func TestInitialPublicationMalformedSourceRefRemainsUncertain(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"native", "receipt", "association"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			armed, fired := window != "association", false
			mutate := func(raw value.Map) error {
				if armed && !fired {
					fired = true
					value.Obj(raw["head"])["ref"] = ""
				}
				return nil
			}
			if window == "native" {
				x.postMutation = mutate
			} else {
				x.readMutation = mutate
			}
			if window == "association" {
				x.f.afterDevelop = func(_ *Runtime, out Outcome) error {
					if initial := value.Obj(out.Report["initial_publication"]); initial["initial_publication_complete"] != true {
						return errors.New("association did not reach verified publication")
					}
					armed = true
					return nil
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal("malformed source ref accepted", status, err)
			}
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			before, err := storage.Read(filepath.Join(control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if before["go_initial_publication_stop"] != nil {
				t.Fatal("malformed ref permanently consumed original authority", before)
			}
			calls, ops := value.Clone(x.f.calls), x.operations(t)
			x.postMutation, x.readMutation, x.f.afterDevelop = nil, nil, nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil {
					t.Fatal(err)
				}
				if (initialReport(status)["initial_publication_complete"] == true) != (window != "native") {
					t.Fatal("restoration lost original result uncertainty", window, status)
				}
			}
			after, err := storage.Read(filepath.Join(control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if after["go_initial_publication_stop"] != nil || x.creates != 1 || !value.Equal(x.f.calls, calls) || !value.Equal(before["tasks"], after["tasks"]) {
				t.Fatal("malformed recovery replayed or changed original tasks", status, after)
			}
			current := x.operations(t)
			if len(current) != len(ops) {
				t.Fatal("restoration replaced original operations", ops, current)
			}
			for i, op := range ops {
				for _, field := range []string{"operation_id", "request", "request_hash", "intent", "response"} {
					if !value.Equal(op[field], current[i][field]) {
						t.Fatal("restoration changed original publication identity", field, op, current[i])
					}
				}
			}
		})
	}
}

func newInitialSelectedDecisionFixture(t *testing.T, liveSource bool) (*initialFixture, value.Map) {
	t.Helper()
	x := newInitialFixture(t)
	live := value.Map{"id": 123, "body": "capability snapshot", "updated_at": "2026-12-15T00:00:00Z", "user": value.Map{"id": 7}}
	api := x.f.api()
	x.f.apiOverride = func() github.API {
		return issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if method == "GET" && path == "repos/o/r/issues/comments/123" {
				return value.Clone(live), nil
			}
			return api.Call(ctx, method, path, body)
		})
	}
	setup := x.f.runtimeSetup
	seeded := false
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		if seeded {
			return nil
		}
		seeded = true
		s, err := r.decisionStore()
		if err != nil {
			return err
		}
		if _, err = s.PutArea(context.Background(), "", decisions.Area{ID: "capability", Revision: 1, Name: "capability snapshot", Description: "capability snapshot", Includes: []string{"capability snapshot"}, ConfusedWith: []string{}}); err != nil {
			return err
		}
		source := decisions.Source{ID: "implementation-selection-proof", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}
		data := []byte("capability snapshot")
		if liveSource {
			source.Kind = "comment"
			source.Author = "github:7"
			source.Endpoint = "repos/o/r/issues/comments/123"
			var err error
			data, err = value.Canonical(live)
			if err != nil {
				return err
			}
		}
		src, err := s.Capture(context.Background(), source, data)
		if err != nil {
			return err
		}
		d := decisions.Decision{ID: "implementation-selection", Revision: 1, Constraint: "capability snapshot", Rationale: "capability snapshot", UnsafeSimplification: "capability snapshot", Consequence: "capability snapshot", Scope: decisions.Scope{Statement: "capability snapshot", Clauses: []decisions.Clause{{Areas: []decisions.AreaRef{{ID: "capability", Revision: 1}}, Conditions: []string{"capability"}}}}, Status: "provisional", Sources: []string{src.ID}, DiscoveredAt: "2026-12-15T00:00:00Z"}
		if _, err = s.PutDecision(context.Background(), "", d); err != nil {
			return err
		}
		_, err = s.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil })
		return err
	}
	return x, live
}

func TestInitialPublicationRecoveryRevalidatesImplementationSelections(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"catalog-rationale", "live-source"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			x, live := newInitialSelectedDecisionFixture(t, change == "live-source")
			x.lost = true
			status, err := x.f.run(nil)
			if err != nil || x.creates != 1 {
				t.Fatal("initial native setup failed", status, err)
			}
			selected := value.Obj(value.Obj(x.f.observed[x.f.id+"/implementation"]["inputs"])["repository_decisions"])
			if !strings.Contains(fmt.Sprint(selected["commitments"]), "implementation-selection") {
				t.Fatal("implementation did not consume selective decision", selected)
			}
			for id, assignment := range x.f.observed {
				if strings.Contains(id, "/issue-alternatives/") && strings.Contains(fmt.Sprint(value.Obj(assignment["inputs"])["repository_decisions"]), "implementation-selection") {
					t.Fatal("decision was not implementation-only", id, assignment)
				}
			}
			s, err := x.f.last.decisionStore()
			if err != nil {
				t.Fatal(err)
			}
			catalogBefore, err := s.Read("")
			if err != nil {
				t.Fatal(err)
			}
			if change == "live-source" {
				live["body"] = "capability snapshot changed"
				live["updated_at"] = "2026-12-16T00:00:00Z"
			} else {
				d := catalogBefore.Decisions["implementation-selection"][0]
				d.Revision++
				d.Rationale = "capability rationale revised"
				if _, err = s.PutDecision(context.Background(), "", d); err != nil {
					t.Fatal(err)
				}
				if _, err = s.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			catalogAfter, err := s.Read("")
			if err != nil {
				t.Fatal(err)
			}
			if change == "live-source" && !value.Equal(catalogBefore, catalogAfter) {
				t.Fatal("live source stimulus changed catalogue")
			}

			before, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			calls, ops := value.Clone(x.f.calls), x.operations(t)
			x.lost = false
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal("changed consumed implementation decision escaped publication recovery", status, err)
				}
				if !strings.Contains(value.String(status["error"]), "original publication implementation") {
					t.Fatal("denial did not revalidate original implementation", status)
				}
			}
			after, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			if !value.Equal(before, after) || !value.Equal(calls, x.f.calls) || !value.Equal(ops, x.operations(t)) || x.creates != 1 {
				t.Fatal("freshness denial replayed or mutated original history", status)
			}
			if change == "live-source" {
				observed, err := s.Read("")
				if err != nil {
					t.Fatal(err)
				}
				if !observed.Sources["implementation-selection-proof"].Stale || observed.Coverage.Candidates["implementation-selection"] != "origins" {
					t.Fatal("changed original proof did not retain reassessment obligation", observed)
				}
				live["body"], live["updated_at"] = "capability snapshot", "2026-12-15T00:00:00Z"
				for i := 0; i < 2; i++ {
					status, err = x.f.run(&tasks.Continuation{})
					if err != nil || initialReport(status)["initial_publication_complete"] == true || x.creates != 1 || !value.Equal(calls, x.f.calls) {
						t.Fatal("restoration silently renewed observed-stale source authority", status, err)
					}
				}
			}

		})
	}
}

func newScopedDevelopmentReportFixture(t *testing.T) (*initialFixture, value.Map) {
	t.Helper()
	return scopedDevelopmentFixture(t, 12, 22)
}

func scopedDevelopmentFixture(t *testing.T, decisionsCount, repeats int) (*initialFixture, value.Map) {
	t.Helper()
	x := newInitialFixture(t)
	scope := value.Map{"paths": []string{"first.go"}}
	x.f.inputs = value.Map{"decision_scope": scope}
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		ctx := context.Background()
		store, err := r.decisionStore()
		if err != nil {
			return err
		}
		catalog, err := store.Read("")
		if err != nil || catalog.Coverage.Candidates["decision-00"] == "accepted" {
			return err
		}
		source, err := store.Capture(ctx, decisions.Source{ID: "fixture-proof", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte("fixture behavior"))
		if err != nil {
			return err
		}
		ids := make([]string, 0, decisionsCount)
		for i := range decisionsCount {
			path := "first.go"
			if i == decisionsCount-1 {
				path = "unrelated.go"
			}
			d := decisions.Decision{ID: fmt.Sprintf("decision-%02d", i), Revision: 1, Status: "provisional", Constraint: strings.Repeat("Retain exact behavior of "+path+". ", repeats),
				Rationale: "Preserves accepted output", UnsafeSimplification: "Drop normalization", Consequence: "Changes output",
				Scope:   decisions.Scope{Statement: path, Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: path}}}}},
				Sources: []string{source.ID}, DiscoveredAt: "2026-12-15T00:00:00Z"}
			if _, err = store.PutDecision(ctx, "", d); err != nil {
				return err
			}
			ids = append(ids, d.ID)
		}
		_, err = store.Update(ctx, "", func(c *decisions.Catalog) error {
			for _, id := range ids {
				c.Coverage.Candidates[id] = "accepted"
			}
			return nil
		})
		return err
	}
	return x, scope
}

func TestDevelopmentExplicitDecisionScopeReachesAlternativesAndImplementation(t *testing.T) {
	t.Parallel()
	x, scope := newScopedDevelopmentReportFixture(t)
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if strings.HasSuffix(id, "/issue-alternatives/assessment") {
			report["work_type"] = "small_fix"
			value.Obj(value.List(report["rubrics"])[0])["work_type"] = "small_fix"
		}
		return report
	}
	x.f.nativeCall = func(ctx context.Context, id string, request agents.Request) error {
		for suffix, fields := range map[string][]string{
			"/issue-alternatives/assessment": {
				`work_type to exactly "small_fix", "feature" or "mixed"`,
				`Rubric work_type is exactly "small_fix" or "feature"`,
				"positive integers totaling 100", `exactly "0", "50", "100"`,
			},
			"/issue-alternatives/comparison-0": {
				`kind "smallest" and one of kind "alternative"`,
				"nonempty strings approach, components, pros, cons, handled_edges, unhandled_edges",
				"integers 0 <= min <= expected <= max", "feasible and recommended are JSON booleans",
				"confirmed failures to meet requirements in feasibility_reason",
				"material_doubts only for unresolved materially relevant uncertainty, including in infeasible options",
				"ratings and rating_evidence are objects keyed by exactly the retained rubric criteria",
			},
			"/issue-alternatives/selection-0": {
				`mode to "auto", confident to a JSON boolean`,
				"Choice is a compared option ID string or null", "rejection_reasons object mapping each other option ID",
			},
		} {
			if !strings.HasSuffix(id, suffix) {
				continue
			}
			instructions := request.Agent.Instructions
			if suffix == "/issue-alternatives/comparison-0" {
				if request.Agent.OutputSchema == nil || !strings.Contains(instructions, "all option fields and coverage") || !strings.Contains(instructions, "8192-byte") {
					return errors.New("the managed comparison did not receive its bounded options contract")
				}
				continue
			}
			if request.Agent.OutputSchema != nil || !strings.Contains(instructions, "8192-byte") {
				return fmt.Errorf("%s did not receive its raw bounded report instructions", suffix)
			}
			for _, field := range fields {
				if !strings.Contains(instructions, field) {
					return fmt.Errorf("%s did not receive its field contract: %s", suffix, field)
				}
			}
			if !strings.Contains(instructions, "cite the applicable test scope") ||
				!strings.Contains(instructions, "test execution still deferred to the implementation") ||
				!strings.Contains(instructions, "does not satisfy the later targeted test, current CI or readiness gates") ||
				strings.Contains(instructions, "Validation execution uses only run_validation") {
				return fmt.Errorf("%s did not receive the source-based validation checklist instructions", suffix)
			}
		}
		if strings.HasSuffix(id, "/implementation") {
			if strings.Contains(request.Agent.Instructions, "Assessment fields") ||
				!strings.Contains(request.Agent.Instructions, "Validation execution uses only run_validation") || request.Agent.OutputSchema != nil {
				return errors.New("implementation did not keep its original validation and raw report contract")
			}
			read := validationTool(t, request.Agent.Tools, "read_assigned_decision")
			focused, err := read.Execute(ctx, []byte(`{"kind":"decision","id":"decision-00","offset":0}`))
			if err != nil || value.Obj(focused)["representation"] != "decision_rationale" ||
				!strings.Contains(value.String(value.Obj(focused)["data"]), "Preserves accepted output") {
				return errors.Join(err, errors.New("first draft did not receive the focused decision rationale"))
			}
			full, err := read.Execute(ctx, []byte(`{"kind":"decision","id":"decision-00","offset":0,"raw":true}`))
			if err != nil || value.Obj(full)["sha256"] != value.Obj(focused)["record_sha256"] ||
				!strings.Contains(value.String(value.Obj(full)["data"]), "Retain exact behavior of first.go.") {
				return errors.Join(err, errors.New("first draft could not read the exact full decision"))
			}
			proof, err := read.Execute(ctx, []byte(`{"kind":"proof","id":"fixture-proof","offset":0,"raw":true}`))
			data, decodeErr := base64.StdEncoding.DecodeString(value.String(value.Obj(proof)["data"]))
			if err != nil || decodeErr != nil || string(data) != "fixture behavior" ||
				value.Obj(value.Clone(value.Obj(proof)["source"]))["sha256"] != value.Hash(data) {
				return errors.Join(err, errors.New("first draft lost access to the selected source"))
			}
			if _, err := read.Execute(ctx, []byte(`{"kind":"decision","id":"decision-11","offset":0,"raw":true}`)); err == nil {
				return errors.New("first draft acquired a decision outside its selected scope")
			}
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 1 {
		t.Fatalf("scoped development did not reach the original draft: %v (%v)", err, status)
	}
	for _, child := range []string{"/issue-alternatives/assessment", "/issue-alternatives/comparison-0", "/implementation"} {
		inputs := value.Obj(x.f.observed[x.f.id+child]["inputs"])
		selection := value.Obj(inputs["repository_decisions"])
		pages := value.List(value.Obj(selection["delivery"])["pages"])
		count := 0
		for _, page := range pages {
			for _, commitment := range value.List(value.Obj(page)["commitments"]) {
				if value.Obj(commitment)["id"] == "decision-11" {
					t.Fatalf("%s selected a non-overlapping path", child)
				}
				count++
			}
		}
		if !value.Equal(inputs["decision_scope"], scope) || len(pages) < 2 || count != 11 || selection["commitments"] != nil {
			t.Fatalf("%s did not consume all 11 original scoped commitments in bounded pages", child)
		}
	}
}

func TestDevelopmentBoundedAssessmentRetainsRejectedOversizedReceipt(t *testing.T) {
	t.Parallel()
	x, _ := newScopedDevelopmentReportFixture(t)
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if strings.HasSuffix(id, "/issue-alternatives/assessment") {
			// Complete and otherwise valid, but duplicates material in prose and
			// produces two deliverables that belong to later stages.
			report["findings"] = []any{strings.Repeat("Repeated supporting explanation. ", 260)}
			report["alternatives"] = []any{strings.Repeat("Proposed implementation approach. ", 60)}
			report["selected_alternative"] = strings.Repeat("Later selection rationale. ", 18)
		}
		return report
	}
	var result value.Map
	x.f.nativeResult = func(request Request, native value.Map) error {
		if strings.HasSuffix(request.ID, "/issue-alternatives/assessment") {
			result = native
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 0 || x.f.calls[x.f.id+"/issue-alternatives/comparison-0"] != 0 || !strings.Contains(value.String(status["error"]), "assignment output exceeds reserved 8 KB") {
		t.Fatalf("oversized assessment was not stopped before comparison and publication: %v (%v)", status, err)
	}
	text := value.String(result["text"])
	report, err := DecodeReport(text)
	if err != nil || report["complete"] != true || len(text) <= decisions.PageBytes || len(value.List(report["checklist"])) != 4 {
		t.Fatalf("in-memory provider did not produce the expected complete oversized report: %v", err)
	}
	root, err := x.f.loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := storage.Read(filepath.Join(root, "native-results", value.String(result["taskId"])+".json"))
	if err != nil || envelope["assignment"] != x.f.id+"/issue-alternatives/assessment" || value.Obj(envelope["result"])["text"] != text {
		t.Fatalf("oversized original SDK receipt was not retained byte-for-byte: %v", err)
	}
}

func TestInitialPublicationRechecksConsumedSourceAtNativeBoundaries(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before-prepare", "before-draft-check", "after-native-result"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			x, live := newInitialSelectedDecisionFixture(t, true)
			fired := false
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(observed string) error {
					if observed == phase && !fired && (phase != "after-native-result" || x.creates == 1) {
						fired = true
						live["body"] = "changed external proof"
						live["updated_at"] = "2026-12-16T00:00:00Z"
					}
					return nil
				}
			}
			status, err := x.f.run(nil)
			expected := 0
			if phase == "after-native-result" {
				expected = 1
			}
			if err != nil || !fired || x.creates != expected || initialReport(status)["initial_publication_complete"] == true || !strings.Contains(value.String(status["error"]), "original publication implementation") {
				t.Fatal("native boundary ignored consumed live source", status, err, x.creates)
			}
			before, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			calls, ops := value.Clone(x.f.calls), x.operations(t)
			x.f.beforeDevelop = nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal("stale native-boundary evidence became accepted", status, err)
				}
			}
			after, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			if !value.Equal(before, after) || !value.Equal(calls, x.f.calls) || !value.Equal(ops, x.operations(t)) || x.creates != expected {
				t.Fatal("source freshness block replayed or reset original work", status)
			}
		})
	}
}

func TestInitialPublicationNativeReceiptGapRecovery(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"push", "create"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			fired := false
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(phase string) error {
					if phase == "after-native-result" && !fired && ((kind == "push" && x.creates == 0) || (kind == "create" && x.creates == 1)) {
						fired = true
						return errors.New("process interrupted after native result before journal receipt")
					}
					return nil
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal(status, err)
			}
			ops := x.operations(t)
			pending := false
			for _, op := range ops {
				if op["status"] == "pending" {
					pending = true
				}
			}
			if !pending {
				t.Fatal("lost result did not preserve pending intent", ops)
			}
			x.f.beforeDevelop = nil
			status, err = x.f.run(&tasks.Continuation{})
			if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
				t.Fatal(status, err, x.creates)
			}
		})
	}
}
func TestInitialPublicationLostCreateResponseAndUnknownAttribution(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.lost = true
			x.hideResponse = missing
			status, err := x.f.run(nil)
			if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal(status, err)
			}
			x.lost = false
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil {
					t.Fatal(err)
				}
				if missing == (initialReport(status)["initial_publication_complete"] == true) {
					t.Fatal("lost native proof changed attribution", status)
				}
			}
			if x.creates != 1 {
				t.Fatal("uncertain create resent", x.creates)
			}
		})
	}
}

func initialExternalCommit(r *Runtime, parent, path, content string) (string, error) {
	ctx := context.Background()
	directory, err := os.MkdirTemp("", "initial-external-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(directory)
	index := filepath.Join(directory, "index")
	git := func(input []byte, args ...string) (string, error) {
		raw, err := tasks.ControllerGit(ctx, r.Directory, index, input, args...)
		return strings.TrimSpace(string(raw)), err
	}
	if _, err = git(nil, "read-tree", parent); err != nil {
		return "", err
	}
	blob, err := git([]byte(content), "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	if _, err = git([]byte("100644 "+blob+"\t"+path+"\x00"), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := git(nil, "write-tree")
	if err != nil {
		return "", err
	}
	return tasks.ControllerCommitTree(ctx, r.Directory, tree, parent, "External compatible work\n", value.Map{"name": "External Author", "email": "external@example.invalid", "date": "2026-12-16T00:00:00Z"})
}
func TestInitialPublicationCompatibleMovementAndOriginalAttribution(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"after-push", "diverged-after-push", "after-create", "target-before-prepare"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			fired := false
			external := ""
			original := ""
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(phase string) error {
					if fired {
						return nil
					}
					if window == "target-before-prepare" && phase == "before-prepare" {
						fired = true
						var err error
						external, err = initialExternalCommit(r, x.f.tip, "external.txt", "target work\n")
						if err != nil {
							return err
						}
						if _, err := tasks.ControllerPush(context.Background(), r.Directory, "file://"+x.remote, external, "refs/heads/main", x.f.tip); err != nil {
							return err
						}
						return nil
					}
					if (window == "after-push" || window == "diverged-after-push") && phase == "after-native-result" && x.creates == 0 {
						fired = true
						var err error
						original, err = gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
						if err != nil {
							return err
						}
						parent := original
						if window == "diverged-after-push" {
							parent = x.f.tip
						}
						external, err = initialExternalCommit(r, parent, "external.txt", "external branch work\n")
						if err != nil {
							return err
						}
						if window == "diverged-after-push" {
							if _, err = tasks.Git(context.Background(), r.Directory, "push", "--porcelain", "--force-with-lease=refs/heads/dk-workflows/"+x.f.id+":"+original, "file://"+x.remote, external+":refs/heads/dk-workflows/"+x.f.id); err != nil {
								return err
							}
						} else if _, err = tasks.ControllerPush(context.Background(), r.Directory, "file://"+x.remote, external, "refs/heads/dk-workflows/"+x.f.id, original); err != nil {
							return err
						}
						return errors.New("lost original push reply with compatible movement")
					}
					return nil
				}
			}
			if window == "after-create" {
				x.mutate = func(created value.Map) error {
					var err error
					fired = true
					original = value.String(value.Obj(created["head"])["sha"])
					external, err = initialExternalCommit(x.f.last, original, "external.txt", "after create work\n")
					if err != nil {
						return err
					}
					if _, err := tasks.ControllerPush(context.Background(), x.f.last.Directory, "file://"+x.remote, external, "refs/heads/dk-workflows/"+x.f.id, original); err != nil {
						return err
					}
					return nil
				}
			}
			// The runner sets last after beforeDevelop and before any publication effect.
			status, err := x.f.run(nil)
			if err != nil || !fired {
				t.Fatal(status, err)
			}
			if window != "target-before-prepare" && initialReport(status)["initial_publication_complete"] == true {
				t.Fatal("movement reused stale publication head", status)
			}
			x.mutate = nil
			x.f.beforeDevelop = nil
			if window != "target-before-prepare" {
				status, err = x.f.run(&tasks.Continuation{})
			}
			if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
				t.Fatalf("publication did not integrate compatible movement: error=%v statuserror=%v report=%v", err, status["error"], value.Obj(value.Obj(status["result"])["report"]))
			}
			remote, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
			if err != nil {
				t.Fatal(err)
			}
			plan, _, err := x.f.last.Workspace.ReconcileCommits(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, ancestor := range []string{plan.After.Head, external} {
				if _, err = tasks.Git(context.Background(), x.f.last.Directory, "merge-base", "--is-ancestor", ancestor, remote); err != nil {
					t.Fatal("external or original first-code ancestry lost", ancestor, remote)
				}
			}
			if initialReport(status)["head"] != remote || x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 {
				t.Fatal("movement reused stale head or replayed semantic work", status, x.f.calls)
			}
		})
	}
}

func TestInitialPublicationUnsentRetirementAfterMovement(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	fired, external := false, ""
	x.f.beforeDevelop = func(r *Runtime) {
		r.initialPublicationFault = func(phase string) error {
			if phase == "before-draft-check" && !fired {
				fired = true
				head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return err
				}
				external, err = initialExternalCommit(r, head, "external.txt", "before dispatch\n")
				if err != nil {
					return err
				}
				if _, err = tasks.ControllerPush(context.Background(), r.Directory, "file://"+x.remote, external, "refs/heads/dk-workflows/"+x.f.id, head); err != nil {
					return err
				}
			}
			return nil
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !fired || x.creates != 0 || initialReport(status)["initial_publication_complete"] == true {
		t.Fatal(status, err)
	}
	var original value.Map
	for _, op := range x.operations(t) {
		if value.Obj(op["request"])["kind"] == "initial-draft" {
			original = op
		}
	}
	if original == nil || original["status"] != "prepared" || original["intent"] != nil {
		t.Fatal(original)
	}
	x.f.beforeDevelop = nil
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
		t.Fatal(status, err)
	}
	retired := false
	for _, op := range x.operations(t) {
		if op["operation_id"] == original["operation_id"] {
			retired = op["status"] == "not_applied" && op["intent"] == nil && op["response"] == nil && value.Equal(op["request"], original["request"]) && value.Obj(op["unsent_retirement"])["request_hash"] == original["request_hash"]
		}
	}
	if !retired || x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 {
		t.Fatal("unsent original lost or semantic work replayed", x.f.calls)
	}
	head := value.String(initialReport(status)["head"])
	if _, err := tasks.Git(context.Background(), x.f.last.Directory, "merge-base", "--is-ancestor", external, head); err != nil {
		t.Fatal("external work lost", err)
	}
}

func TestInitialPublicationConflictingExternalWorkRemainsBlocked(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	fired, external := false, ""
	x.f.beforeDevelop = func(r *Runtime) {
		r.initialPublicationFault = func(phase string) error {
			if phase == "after-native-result" && !fired && x.creates == 0 {
				fired = true
				head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return err
				}
				external, err = initialExternalCommit(r, x.f.tip, "first.go", "package external\n")
				if err != nil {
					return err
				}
				if _, err = tasks.Git(context.Background(), r.Directory, "push", "--porcelain", "--force-with-lease=refs/heads/dk-workflows/"+x.f.id+":"+head, "file://"+x.remote, external+":refs/heads/dk-workflows/"+x.f.id); err != nil {
					return err
				}
				return errors.New("original push result interrupted before conflicting rewrite observed")
			}
			return nil
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !fired {
		t.Fatal(status, err)
	}
	x.f.beforeDevelop = nil
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] == true || x.creates != 0 {
			t.Fatal(status, err)
		}
		head, resolveErr := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
		if resolveErr != nil || head != external {
			t.Fatal("foreign conflict overwritten", head, resolveErr)
		}
	}
	if x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 {
		t.Fatal("original semantic work replayed", x.f.calls)
	}
	repair := false
	for id, calls := range x.f.calls {
		if strings.HasPrefix(id, x.f.id+"/initial-publication/external-integration/") {
			repair = calls == 1
		}
	}
	if !repair {
		t.Fatal("conflict did not reach bounded original native repair", x.f.calls)
	}
}

func TestInitialPublicationLifecycleStopAndReadbackUncertainty(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"closed", "merged", "ready", "deleted", "permission", "unavailable", "wrong-base", "wrong-source", "wrong-head"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.lost = true
			status, err := x.f.run(nil)
			if err != nil || x.creates != 1 {
				t.Fatal(status, err)
			}
			x.lost = false
			original := value.Clone(x.created).(value.Map)
			var deleted string
			switch scenario {
			case "closed":
				x.created["state"] = "closed"
			case "merged":
				x.created["merged"] = true
			case "ready":
				x.created["draft"] = false
			case "deleted":
				deleted = value.String(value.Obj(x.created["head"])["sha"])
				if _, err = tasks.Git(context.Background(), x.remote, "update-ref", "-d", "refs/heads/dk-workflows/"+x.f.id, deleted); err != nil {
					t.Fatal(err)
				}
			case "permission":
				x.deny = true
			case "unavailable":
				x.unavailable = true
			case "wrong-base":
				value.Obj(x.created["base"])["ref"] = "other"
			case "wrong-source":
				value.Obj(value.Obj(x.created["head"])["repo"])["full_name"] = "foreign/r"
			case "wrong-head":
				x.readMutation = func(raw value.Map) error { value.Obj(raw["head"])["sha"] = x.f.tip; return nil }
			}
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil {
					t.Fatal(err)
				}
				if initialReport(status)["initial_publication_complete"] == true || x.creates != 1 {
					t.Fatal("unsafe lifecycle/readback accepted or resent", status)
				}
			}
			if scenario == "closed" || scenario == "merged" || scenario == "deleted" {
				x.created = original
				if deleted != "" {
					if _, err = tasks.Git(context.Background(), x.remote, "update-ref", "refs/heads/dk-workflows/"+x.f.id, deleted, strings.Repeat("0", 40)); err != nil {
						t.Fatal(err)
					}
				}
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal("terminal stop revived by external reopening/recreation", status, err)
				}
			}
		})
	}
}

func TestInitialPublicationDistinctScopedPushAndCreateAnswers(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.requestText = "Implement https://github.com/o/r/issues/7. Ask before publication."
	x.f.policy = &policies.Policy{ID: "initial-publication", Source: policies.Source{Kind: "request", Quote: "Ask before publication."}, Instruction: "Ask before publication.", Scope: policies.Scope{Tasks: []string{"initial-publication"}, Modes: []string{"implementation"}, Paths: []decisions.Selector{{Kind: "file", Path: "first.go"}}}, Interpretation: "structured"}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 0 {
		t.Fatal(status, err)
	}
	var boundaries []string
	for _, wanted := range []string{"push", "publication"} {
		state, err := policies.Read(context.Background(), x.f.last.Engine.Lifecycle)
		if err != nil {
			t.Fatal(err)
		}
		questions := []policies.Question{}
		for _, q := range state.Questions {
			if q.Purpose == "action" && q.Answer == nil {
				questions = append(questions, q)
			}
		}
		if len(questions) != 1 || questions[0].Scope.Boundary != wanted {
			t.Fatal("missing distinct scoped boundary question", wanted, questions, status["error"])
		}
		q := questions[0]
		boundaries = append(boundaries, q.Scope.Boundary)
		m := x.f.manager()
		_, err = m.Answer(context.Background(), x.f.id, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I permit this exact publication boundary.", Interpretation: "permit this exact publication boundary", Permit: true})
		closeIssueAlternativeManager(t, m)
		if err != nil {
			t.Fatal(err)
		}
		if x.creates != 0 {
			t.Fatal("answer resumed or published")
		}
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil {
			t.Fatal(err)
		}
		if wanted == "push" && x.creates != 0 {
			t.Fatal("push answer authorized PR creation", status)
		}
	}
	if initialReport(status)["initial_publication_complete"] != true || x.creates != 1 || len(boundaries) != 2 {
		t.Fatal(status, boundaries)
	}
	association := value.Clone(status["development_pr"])
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || !value.Equal(status["development_pr"], association) || x.creates != 1 {
		t.Fatal("association/retry changed original permission or receipt", status, err)
	}
}

func TestManagedDevelopmentHandsOffExactDesignAcrossRubrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		conflict, claude bool
	}{
		{name: "same-design"},
		{name: "different-design", conflict: true},
		{name: "structured-Claude", claude: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Keep paged delivery with fewer, longer decisions. The dedicated
			// scope and oversized-report tests cover the large catalog.
			x, _ := scopedDevelopmentFixture(t, 5, 65)
			x.f.multiscope = true
			const commentary = "Finished the independent review.\n"
			criterion := "quality"
			if tc.claude {
				criterion = "source/reliability"
			}
			if tc.claude {
				x.f.nativeModel = "claude-sonnet-fixture"
				x.f.nativeResponse = func(id string, native agents.Request, raw []byte) (agents.Response, error) {
					if id == x.f.id+"/issue-alternatives/assessment" {
						if !value.Equal(native.Agent.OutputSchema, developmentAssessmentOutputSchema()) ||
							!strings.Contains(native.Agent.Instructions, "one short measurable condition for each 0/50/100 anchor") {
							return agents.Response{}, errors.New("Claude assessment lacks its structured schema or pinned compact guide")
						}
						return agents.Response{Text: commentary + `{"complete":false}`, Structured: raw}, nil
					}
					if strings.Contains(id, "/issue-alternatives/comparison-") {
						if native.Agent.OutputSchema == nil || native.Agent.Provider != agents.Claude {
							return agents.Response{}, errors.New("Claude comparison lacks the structured output schema")
						}
						return agents.Response{Text: commentary + "{\"complete\":false}", Structured: raw}, nil
					}
					if id == x.f.id+"/implementation" && !value.Equal(native.Agent.OutputSchema, initialDevelopmentOutputSchema()) {
						return agents.Response{}, errors.New("first Claude implementation lacks its structured output schema")
					}
					if native.Agent.OutputSchema != nil {
						if strings.Contains(id, "/issue-alternatives/") {
							return agents.Response{}, errors.New("structured comparison format escaped its assigned role")
						}
						return agents.Response{Text: string(raw), Structured: raw}, nil
					}
					return agents.Response{Text: string(raw)}, nil
				}
			}
			x.f.inputs["earlier_selected_design"] = value.Map{"option_id": "user-supplied-lookalike"}
			var earlierDesign value.Map
			x.f.nativeCall = func(ctx context.Context, id string, request agents.Request) error {
				if !strings.Contains(id, "/issue-alternatives/comparison-") || strings.Contains(id, "/comparison-evidence-") {
					return nil
				}
				if !strings.Contains(request.Agent.Instructions, "every requested phase, including any deferred repair") {
					return errors.New("comparison did not receive whole-problem phase guidance")
				}
				inputs := value.Obj(x.f.observed[id]["inputs"])
				rubrics := value.List(value.Obj(inputs["assessment"])["rubrics"])
				if tc.claude && (len(rubrics) != 1 || !value.Equal(value.Obj(value.Obj(rubrics[0])["weights"])[criterion], 100)) {
					return errors.New("comparison did not receive the arbitrary criterion in its Go rubric map")
				}
				if strings.HasSuffix(id, "/comparison-0") {
					if inputs["earlier_selected_design"] != nil {
						return errors.New("first comparison received an unverified earlier design")
					}
					return nil
				}
				if len(rubrics) != 1 || value.Obj(rubrics[0])["id"] != "secondary" ||
					value.Obj(value.Obj(inputs["alternatives_report_delivery"])["reports"])["assessment"] == nil {
					return errors.New("later comparison did not receive its assigned rubric and exact assessment reference")
				}
				expected, err := developmentMaterialDesign(value.Map{"solutions": []any{issueSolution("a", "alternative", 90)}}, "a")
				if err != nil {
					return err
				}
				handoff := value.Obj(inputs["earlier_selected_design"])
				if handoff["option_id"] != "a" || handoff["rubric"] != "whole" || handoff["design"] != nil ||
					!strings.Contains(request.Agent.Instructions, "copy all ten design fields verbatim") ||
					!strings.Contains(request.Agent.Instructions, "Independently assess") {
					return errors.New("later comparison did not receive the inline identifiers and independent scoring instruction")
				}
				reader := validationTool(t, request.Agent.Tools, "read_assigned_alternatives_report")
				page, err := reader.Execute(ctx, []byte(`{"report":"earlier_selected_design","offset":0}`))
				if err != nil {
					return err
				}
				result := value.Obj(page)
				earlierDesign, err = value.Object([]byte(value.String(result["data"])))
				refs := value.Obj(value.Obj(inputs["alternatives_report_delivery"])["reports"])
				if err != nil || result["next_offset"] != nil || result["sha256"] != value.Obj(refs["earlier_selected_design"])["sha256"] ||
					result["sha256"] != value.MustDigest(earlierDesign) || earlierDesign["option_id"] != handoff["option_id"] ||
					earlierDesign["rubric"] != handoff["rubric"] || !value.Equal(earlierDesign["design"], expected) {
					return errors.New("later comparison did not receive the full exact earlier design in its assigned read")
				}
				if _, err := reader.Execute(ctx, []byte(`{"report":"another_design","offset":0}`)); err == nil {
					return errors.New("later comparison could read an unassigned design")
				}
				return nil
			}
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if tc.claude && id == x.f.id+"/issue-alternatives/assessment" {
					for _, raw := range value.List(report["rubrics"]) {
						rubric := value.Obj(raw)
						rubric["weights"] = value.Map{criterion: 100}
						rubric["anchors"] = value.Map{criterion: value.Obj(rubric["anchors"])["quality"]}
					}
				}
				if tc.claude && (strings.HasSuffix(id, "/comparison-0") || strings.HasSuffix(id, "/comparison-1")) {
					for _, raw := range value.List(report["solutions"]) {
						option := value.Obj(raw)
						option["ratings"] = value.Map{criterion: value.Obj(option["ratings"])["quality"]}
						option["rating_evidence"] = value.Map{criterion: value.Obj(option["rating_evidence"])["quality"]}
					}
				}
				if tc.claude && id == x.f.id+"/implementation" {
					report["summary"] = "Completed the selected first implementation."
				}
				if tc.claude && strings.HasSuffix(id, "/comparison-0") {
					report["summary"] = "Compared both designs against the first rubric."
				}
				if strings.HasSuffix(id, "/comparison-1") {
					if tc.claude {
						report["summary"] = "Compared both designs against the second rubric."
					}
					options := value.List(report["solutions"])
					option := value.Obj(options[0])
					for key, field := range value.Obj(earlierDesign["design"]) {
						option[key] = field
					}
					option["ratings"] = value.Map{criterion: 84}
					option["rating_evidence"] = value.Map{criterion: "The secondary scope independently verifies the trade-off."}
					if tc.conflict {
						option["id"] = "different-design"
						option["approach"] = "Replace the two-phase design with a one-phase migration."
					}
				}
				return report
			}
			status, err := x.f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.conflict {
				report := issueAlternativesReport(status)
				if x.creates != 0 || x.f.calls[x.f.id+"/implementation"] != 0 ||
					report["prerequisite"] != "selection" || !strings.Contains(value.String(report["reason"]), "designs conflict") {
					t.Fatalf("divergent selected design escaped its exact blocking gate: %v", status)
				}
				return
			}
			if x.creates != 1 {
				t.Fatalf("the same supported design did not reach the original draft: %v", status)
			}
			proof, err := x.f.last.developmentProof(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for rubric, expected := range map[string]float64{"whole": 90, "secondary": 84} {
				compared, err := x.f.last.developmentComparison(proof, rubric)
				if err != nil {
					t.Fatal(err)
				}
				option := value.Obj(value.List(compared["solutions"])[0])
				if option["total"] != expected {
					t.Errorf("rubric %s retained score %v, want %v", rubric, option["total"], expected)
				}
			}
			if tc.claude {
				ctx := context.Background()
				comparisons := []string{"comparison-0", "comparison-1", "comparison-evidence-0", "comparison-evidence-1"}
				for _, name := range comparisons {
					stage := value.Obj(value.Obj(proof["stages"])[name])
					raw, err := x.f.last.Engine.Lifecycle.Outcome(value.Map{"result": stage["result"]})
					if err != nil {
						t.Fatal(err)
					}
					var original Outcome
					if err = decodeOutcome(raw, &original); err != nil {
						t.Fatal(err)
					}
					receipt, err := tasks.ValidateNativeReceipt(ctx, x.f.loc, original.ID, original.NativeEvidence)
					if err != nil || receipt["text"] != commentary+"{\"complete\":false}" ||
						original.NativeEvidence["output_contract"] != tasks.StructuredComparisonPartVersion ||
						!value.Equal(receipt["structured"], original.Report) {
						t.Fatalf("development proof lost verified structured bytes or immutable native text: %v", err)
					}
					withoutContract := value.Clone(original.NativeEvidence).(value.Map)
					delete(withoutContract, "output_contract")
					if _, err := tasks.ValidateNativeReceipt(ctx, x.f.loc, original.ID, withoutContract); err == nil {
						t.Fatal("retained structured evidence silently fell back to raw text")
					}
				}
				if _, err := x.f.run(&tasks.Continuation{}); err != nil || x.creates != 1 {
					t.Fatalf("resuming the published proof did not reuse its exact structured comparisons: %v", err)
				}
				for _, name := range comparisons {
					if x.f.calls[x.f.id+"/issue-alternatives/"+name] != 1 {
						t.Fatalf("resuming the published proof repeated %s", name)
					}
				}
			}
		})
	}
}
