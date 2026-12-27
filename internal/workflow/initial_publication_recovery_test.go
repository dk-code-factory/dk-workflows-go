package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func initialOperationBytes(t *testing.T, path string) value.Map {
	t.Helper()
	files := value.Map{}
	err := filepath.WalkDir(filepath.Dir(path), func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[name] = value.Map{"bytes": string(data), "mode": int(info.Mode())}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestInitialPublicationSharedHomePreservesForeignPendingIntegration(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	r, _, request, _ := integrationDiverged(t, x.f.loc)
	r.integrationFault = func(point string) error {
		if point == "after-push" {
			return errors.New("lost foreign integration reply")
		}
		return nil
	}
	if _, err := r.ObserveBoundary(integrationTestContext(t), "publication", request); err == nil {
		t.Fatal("foreign native push did not retain pending outcome")
	}
	j, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := j.Operations(r.PR)
	if err != nil || len(ops) != 1 || ops[0]["status"] != "pending" {
		t.Fatal(ops, err)
	}
	foreignPath := value.String(ops[0]["operation"])
	foreign := initialOperationBytes(t, foreignPath)
	fired := false
	x.f.beforeDevelop = func(r *Runtime) {
		r.initialPublicationFault = func(phase string) error {
			if phase == "after-native-result" && !fired {
				fired = true
				return errors.New("initial push receipt gap")
			}
			return nil
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !fired || x.creates != 0 {
		t.Fatal(status, err)
	}
	x.f.beforeDevelop = nil
	before, err := x.implementationStore(t).Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
			t.Fatal("foreign pending integration blocked original initial workflow", status, err)
		}
	}
	after, err := x.implementationStore(t).Read()
	// Association adds only its exact controller-owned budget provenance. Native
	// entries, consumed runs, originals and foreign progress must remain exact.
	expected := value.Clone(before).(value.Map)
	expected["go_development_budget_links"] = value.Map{x.f.id: value.Map{"subject": x.f.last.Effects.Subject, "repository": x.f.last.Repository}}
	if err != nil || !value.Equal(expected, after) || !value.Equal(calls, x.f.calls) {
		t.Fatal("shared-home recovery replaced original tasks", err)
	}
	if !value.Equal(foreign, initialOperationBytes(t, foreignPath)) {
		t.Fatal("initial workflow touched foreign operation bytes or modes")
	}
	if r.Locations.Home != x.f.loc.Home || r.PR == "" || r.Directory == x.f.last.Directory {
		t.Fatal("fixture did not retain two identities in one state home")
	}
}

func TestInitialPublicationPendingDraftIntegratesDivergentSource(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.lost = true
	original, external := "", ""
	x.mutate = func(created value.Map) error {
		original = value.String(value.Obj(created["head"])["sha"])
		var err error
		external, err = initialExternalCommit(x.f.last, x.f.tip, "external.txt", "divergent post-create work\n")
		if err != nil {
			return err
		}
		_, err = tasks.Git(context.Background(), x.f.last.Directory, "push", "--porcelain", "--force-with-lease=refs/heads/dk-workflows/"+x.f.id+":"+original, "file://"+x.remote, external+":refs/heads/dk-workflows/"+x.f.id)
		return err
	}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true {
		t.Fatal(status, err)
	}
	var draft value.Map
	for _, op := range x.operations(t) {
		if value.Obj(op["request"])["kind"] == "initial-draft" {
			draft = op
		}
	}
	if draft == nil || draft["status"] != "pending" || draft["response"] == nil {
		t.Fatal("fixture did not retain attributable dispatched draft", draft)
	}
	before, err := x.implementationStore(t).Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	x.lost = false
	x.mutate = nil
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
			t.Fatal("pending create prevented compatible divergent integration", status, err)
		}
	}
	remote, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	for _, ancestor := range []string{original, external} {
		if _, err = tasks.Git(context.Background(), x.f.last.Directory, "merge-base", "--is-ancestor", ancestor, remote); err != nil {
			t.Fatal("lost original/external ancestry", ancestor, remote, err)
		}
	}
	after, err := x.implementationStore(t).Read()
	// Association adds only its exact controller-owned budget provenance. Native
	// entries, consumed runs, originals and foreign progress must remain exact.
	expected := value.Clone(before).(value.Map)
	expected["go_development_budget_links"] = value.Map{x.f.id: value.Map{"subject": x.f.last.Effects.Subject, "repository": x.f.last.Repository}}
	if err != nil || !value.Equal(expected, after) {
		t.Fatal("divergent create recovery replaced original tasks", err)
	}
	if remote == original || remote == external || !value.Equal(calls, x.f.calls) {
		t.Fatal("integration did not merge or replayed semantic work", remote, x.f.calls)
	}
	for _, op := range x.operations(t) {
		if op["operation_id"] == draft["operation_id"] {
			for _, field := range []string{"operation_id", "request", "request_hash", "intent", "response"} {
				if !value.Equal(op[field], draft[field]) {
					t.Fatal("draft original replaced", field)
				}
			}
			return
		}
	}
	t.Fatal("original draft disappeared")
}

func TestInitialPublicationSourceMovesBeforeCreateResponse(t *testing.T) {
	t.Parallel()
	for _, topology := range []string{"descendant", "divergent"} {
		for _, window := range []string{"native-result-gap", "journal-response-gap"} {
			t.Run(topology+"/"+window, func(t *testing.T) {
				t.Parallel()
				x := newInitialFixture(t)
				original, external := "", ""
				x.apiMutation = func(method, path string) error {
					if method != "POST" || path != "repos/o/r/pulls" || external != "" {
						return nil
					}
					var err error
					original, err = gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
					if err != nil {
						return err
					}
					parent := original
					if topology == "divergent" {
						parent = x.f.tip
					}
					external, err = initialExternalCommit(x.f.last, parent, "external-before-create.txt", "compatible source before create response\n")
					if err != nil {
						return err
					}
					_, err = tasks.Git(context.Background(), x.f.last.Directory, "push", "--porcelain", "--force-with-lease=refs/heads/dk-workflows/"+x.f.id+":"+original, "file://"+x.remote, external+":refs/heads/dk-workflows/"+x.f.id)
					return err
				}
				x.f.beforeDevelop = func(r *Runtime) {
					r.initialPublicationFault = func(phase string) error {
						if phase == "after-native-result" && x.creates == 1 && window == "native-result-gap" {
							return errors.New("retained native result before journal response")
						}
						return nil
					}
				}
				status, err := x.f.run(nil)
				if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true || value.Obj(x.created["head"])["sha"] != external || external == original {
					t.Fatal("before-response movement not exercised", status, err)
				}
				var draft value.Map
				for _, op := range x.operations(t) {
					if value.Obj(op["request"])["kind"] == "initial-draft" {
						draft = op
					}
				}
				if draft == nil || draft["status"] != "pending" || value.Obj(value.Obj(draft["request"])["approved"])["commit"] != original {
					t.Fatal("original A intent/B result not retained", draft)
				}
				journal, err := publication.New(x.f.last.Locations, x.f.last.Directory)
				if err != nil {
					t.Fatal(err)
				}
				native, err := journal.Response(value.String(draft["operation"]))
				if err != nil || value.Obj(value.Obj(native)["head"])["sha"] != external {
					t.Fatal("original native response did not report B", native, err)
				}
				nativeBytes, err := os.ReadFile(value.String(draft["operation"]) + ".native")
				if err != nil {
					t.Fatal(err)
				}
				before, err := x.implementationStore(t).Read()
				if err != nil {
					t.Fatal(err)
				}
				calls := value.Clone(x.f.calls)
				x.f.beforeDevelop, x.apiMutation = nil, nil
				x.deny = true
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] == true || x.creates != 1 {
					t.Fatal("moved original response bypassed current permission", status, err)
				}
				x.deny = false
				for i := 0; i < 2; i++ {
					status, err = x.f.run(&tasks.Continuation{})
					if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
						t.Fatal("attributable moved-head response prevented integration", status, err)
					}
				}
				remote, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					t.Fatal(err)
				}
				for _, ancestor := range []string{original, external} {
					if _, err = tasks.Git(context.Background(), x.f.last.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", ancestor, remote); err != nil {
						t.Fatal("lost original/observed source ancestry", ancestor, remote, err)
					}
				}
				after, err := x.implementationStore(t).Read()
				expected := value.Clone(before)
				value.Obj(expected)["go_development_budget_links"] = value.Map{x.f.id: value.Map{"subject": x.f.last.Effects.Subject, "repository": x.f.last.Repository}}
				if err != nil || !value.Equal(expected, after) || !value.Equal(calls, x.f.calls) {
					t.Fatal("recovery replaced original tasks or consumed allowances", err)
				}
				found := false
				for _, op := range x.operations(t) {
					if op["operation_id"] != draft["operation_id"] {
						continue
					}
					found = true
					for _, field := range []string{"operation_id", "request", "request_hash", "intent", "response"} {
						if !value.Equal(op[field], draft[field]) {
							t.Fatal("original create evidence replaced", field)
						}
					}
				}
				if !found {
					t.Fatal("original draft disappeared")
				}
				afterNative, err := journal.Response(value.String(draft["operation"]))
				if err != nil || !value.Equal(native, afterNative) {
					t.Fatal("original native result changed", err)
				}
				afterBytes, err := os.ReadFile(value.String(draft["operation"]) + ".native")
				if err != nil || string(nativeBytes) != string(afterBytes) {
					t.Fatal("original native bytes changed", err)
				}
			})
		}
	}
}

func TestInitialPublicationOriginalResponseHeadMustRemainSourceHistory(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing", "malformed", "unavailable", "unrelated-commit", "blob", "foreign-source"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.lost = true
			x.postMutation = func(raw value.Map) error {
				head := value.Obj(raw["head"])
				switch scenario {
				case "missing":
					delete(head, "sha")
				case "malformed":
					head["sha"] = "not-an-oid"
				case "unavailable":
					head["sha"] = strings.Repeat("a", 40)
				case "unrelated-commit":
					commit, err := initialExternalCommit(x.f.last, x.f.tip, "not-on-source.txt", "not source history\n")
					if err != nil {
						return err
					}
					head["sha"] = commit
				case "blob":
					raw, err := tasks.Git(context.Background(), x.f.last.Directory, "rev-parse", "HEAD:first.go")
					if err != nil {
						return err
					}
					head["sha"] = strings.TrimSpace(string(raw))
				case "foreign-source":
					value.Obj(head["repo"])["full_name"] = "foreign/r"
				}
				return nil
			}
			status, err := x.f.run(nil)
			if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal(status, err)
			}
			before, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			calls := value.Clone(x.f.calls)
			ops := x.operations(t)
			x.lost, x.postMutation = false, nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] == true || x.creates != 1 {
					t.Fatal("unproven original head adopted or resent", status, err)
				}
			}
			after, err := x.implementationStore(t).Read()
			if err != nil || !value.Equal(before, after) || !value.Equal(calls, x.f.calls) || !value.Equal(ops, x.operations(t)) {
				t.Fatal("invalid original proof replaced original work", err)
			}
		})
	}
}

func TestInitialPublicationMovedResponseDeletionRemainsStopped(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.lost = true
	x.apiMutation = func(method, path string) error {
		if method != "POST" || path != "repos/o/r/pulls" {
			return nil
		}
		ref := "refs/heads/dk-workflows/" + x.f.id
		original, err := gitstate.Resolve(context.Background(), x.remote, ref, "commit")
		if err != nil {
			return err
		}
		external, err := initialExternalCommit(x.f.last, original, "before-create.txt", "source moved before response\n")
		if err != nil {
			return err
		}
		_, err = tasks.Git(context.Background(), x.f.last.Directory, "push", "--porcelain", "--force-with-lease="+ref+":"+original, "file://"+x.remote, external+":"+ref)
		return err
	}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true {
		t.Fatal(status, err)
	}
	before, err := x.implementationStore(t).Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	x.lost, x.apiMutation = false, nil
	ref, observed := "refs/heads/dk-workflows/"+x.f.id, value.String(value.Obj(x.created["head"])["sha"])
	if _, err = tasks.Git(context.Background(), x.remote, "update-ref", "-d", ref, observed); err != nil {
		t.Fatal(err)
	}
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || initialReport(status)["initial_publication_complete"] == true {
		t.Fatal("deleted observed source completed", status, err)
	}
	if _, err = tasks.Git(context.Background(), x.remote, "update-ref", ref, observed, strings.Repeat("0", 40)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] == true || !strings.Contains(value.String(status["error"]), "branch_deleted") || x.creates != 1 {
			t.Fatal("restoration revived deleted moved-response authority", status, err)
		}
	}
	after, err := x.implementationStore(t).Read()
	if err != nil || !value.Equal(before, after) || !value.Equal(calls, x.f.calls) {
		t.Fatal("terminal recovery replayed original work", err)
	}
}

func TestInitialPublicationTargetMovementAfterRetainedPush(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending", "verified"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			fired := false
			external := ""
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(phase string) error {
					if phase != "after-native-result" || fired || x.creates != 0 {
						return nil
					}
					fired = true
					var err error
					external, err = initialExternalCommit(r, x.f.tip, "target.txt", "post-push target work\n")
					if err != nil {
						return err
					}
					// This upstream message exceeds the controller's own commit limit.
					// Reopening must only validate each originally approved series.
					tree, err := gitstate.Resolve(context.Background(), r.Directory, external, "tree")
					if err != nil {
						return err
					}
					external, err = tasks.ControllerCommitTree(context.Background(), r.Directory, tree, x.f.tip, strings.Repeat("external ", 60)+"\n", value.Map{"name": "External Author", "email": "external@example.invalid", "date": "2026-12-16T00:00:00Z"})
					if err != nil {
						return err
					}
					if _, err = tasks.ControllerPush(context.Background(), r.Directory, "file://"+x.remote, external, "refs/heads/main", x.f.tip); err != nil {
						return err
					}
					if state == "pending" {
						return errors.New("lost original push reply after target advanced")
					}
					return nil
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true {
				t.Fatal(status, err)
			}
			ops := x.operations(t)
			if len(ops) != 1 || ops[0]["status"] != state {
				t.Fatal("wrong retained push schedule", state, ops)
			}
			original := value.Clone(ops[0]["request"])
			before, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			calls := value.Clone(x.f.calls)
			x.f.beforeDevelop = nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
					t.Fatal("retained push rejected compatible current target", status, err)
				}
			}
			remote, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
			if err != nil {
				t.Fatal(err)
			}
			for _, ancestor := range []string{value.String(value.Obj(value.Obj(original)["approved"])["commit"]), external} {
				if _, err = tasks.Git(context.Background(), x.f.last.Directory, "merge-base", "--is-ancestor", ancestor, remote); err != nil {
					t.Fatal(ancestor, remote, err)
				}
			}
			after, err := x.implementationStore(t).Read()
			expected := value.Clone(before)
			value.Obj(expected)["go_development_budget_links"] = value.Map{x.f.id: value.Map{"subject": x.f.last.Effects.Subject, "repository": x.f.last.Repository}}
			if err != nil || !value.Equal(expected, after) {
				t.Fatal("target reconciliation replaced original tasks", err)
			}
			if !value.Equal(calls, x.f.calls) {
				t.Fatal("target reconciliation replayed original work")
			}
			found := false
			for _, current := range x.operations(t) {
				if current["operation_id"] == ops[0]["operation_id"] {
					found = true
					for _, field := range []string{"request", "request_hash", "intent", "response"} {
						if !value.Equal(ops[0][field], current[field]) {
							t.Fatal("target reconciliation replaced original operation", field)
						}
					}
				}
			}
			if !found {
				t.Fatal("original retained push disappeared")
			}
		})
	}
}

func TestInitialPublicationCollisionThenDeletionRetainsObservation(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	collision := ""
	x.f.beforeDevelop = func(r *Runtime) {
		r.initialPublicationFault = func(phase string) error {
			if phase != "before-prepare" || collision != "" {
				return nil
			}
			var err error
			collision, err = initialExternalCommit(r, x.f.tip, "collision.txt", "foreign branch\n")
			if err != nil {
				return err
			}
			_, err = tasks.ControllerCreateBranch(context.Background(), r.Directory, "file://"+x.remote, collision, "refs/heads/dk-workflows/"+x.f.id)
			return err
		}
	}
	status, err := x.f.run(nil)
	if err != nil || collision == "" || !strings.Contains(value.String(status["error"]), "collision") || len(x.operations(t)) != 0 || x.creates != 0 {
		t.Fatal("initial collision schedule not reached", status, err)
	}
	before, err := x.implementationStore(t).Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	if _, err = tasks.Git(context.Background(), x.f.last.Directory, "push", "--porcelain", "--force-with-lease=refs/heads/dk-workflows/"+x.f.id+":"+collision, "file://"+x.remote, ":refs/heads/dk-workflows/"+x.f.id); err != nil {
		t.Fatal(err)
	}
	x.f.beforeDevelop = nil
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || initialReport(status)["initial_publication_complete"] == true || x.creates != 0 || !strings.Contains(value.String(status["error"]), "branch_deleted") {
			t.Fatal("prior collision deletion allowed original branch recreation", status, err)
		}
	}
	after, err := x.implementationStore(t).Read()
	if err != nil || !value.Equal(before, after) || !value.Equal(calls, x.f.calls) || len(x.operations(t)) != 0 {
		t.Fatal("deletion changed original work", err)
	}
	if raw, err := tasks.Git(context.Background(), x.f.last.Directory, "ls-remote", "--heads", "file://"+x.remote, "refs/heads/dk-workflows/"+x.f.id); err != nil || strings.TrimSpace(string(raw)) != "" {
		t.Fatal("deleted branch recreated", string(raw), err)
	}
}

func TestInitialBodyMatches(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		result value.Map
		body   string
		want   bool
	}{
		{name: "empty", result: value.Map{"body": ""}, want: true},
		{name: "null", result: value.Map{"body": nil}, want: true},
		{name: "missing", result: value.Map{}},
		{name: "number", result: value.Map{"body": 0}},
		{name: "null with nonempty request", result: value.Map{"body": nil}, body: "Fixes #7\n"},
		{name: "exact nonempty body", result: value.Map{"body": "Fixes #7\n"}, body: "Fixes #7\n", want: true},
		{name: "different body", result: value.Map{"body": "Fixes #7"}, body: "Fixes #7\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := initialBodyMatches(test.result, test.body); got != test.want {
				t.Fatalf("initialBodyMatches(%v, %q) = %t, want %t", test.result, test.body, got, test.want)
			}
		})
	}
}

func TestInitialPublicationNullableEmptyBodyContract(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		readback any
		valid    bool
	}{
		{name: "null at both boundaries", valid: true},
		{name: "nonstring readback", readback: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.publication.Body = ""
			x.postMutation = func(raw value.Map) error {
				raw["body"] = nil
				return nil
			}
			x.readMutation = func(raw value.Map) error {
				raw["body"] = test.readback
				return nil
			}
			status, err := x.f.run(nil)
			if err != nil || (initialReport(status)["initial_publication_complete"] == true) != test.valid || x.creates != 1 {
				t.Fatal("nullable empty-body contract mismatch", status, err)
			}
			calls := value.Clone(x.f.calls)
			before, err := x.implementationStore(t).Read()
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || (initialReport(status)["initial_publication_complete"] == true) != test.valid || x.creates != 1 {
					t.Fatal("nullable-body recovery changed attribution", status, err)
				}
			}
			after, err := x.implementationStore(t).Read()
			if err != nil || !value.Equal(before, after) || !value.Equal(calls, x.f.calls) {
				t.Fatal("nullable response replayed semantics", err)
			}
		})
	}
}

func TestInitialPublicationUsesRefreshedBase(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"before-first-push", "pending-draft"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			var retry *tasks.Continuation
			if stage == "pending-draft" {
				x.lost = true
				status, err := x.f.run(nil)
				if err != nil || x.creates != 1 || initialReport(status)["initial_publication_complete"] == true {
					t.Fatal("draft response loss did not interrupt publication", status, err)
				}
				x.lost = false
				retry = &tasks.Continuation{}
			}
			updated := ""
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(phase string) error {
					if phase != "before-prepare" {
						return nil
					}
					// Move the target on the permission read after the first
					// complete base observation, before the controller refreshes.
					x.apiMutation = func(method, path string) error {
						if method != "GET" || path != "repos/o/r" || updated != "" {
							return nil
						}
						var err error
						updated, err = initialExternalCommit(r, x.f.tip, "target.txt", "target advanced before push\n")
						if err != nil {
							return err
						}
						_, err = tasks.ControllerPush(context.Background(), r.Directory, "file://"+x.remote, updated, "refs/heads/main", x.f.tip)
						return err
					}
					return nil
				}
			}
			status, err := x.f.run(retry)
			if err != nil || updated == "" || initialReport(status)["initial_publication_complete"] != true || x.creates != 1 {
				t.Fatal("publication did not use the integrated target", updated, initialReport(status), status["error"], err)
			}
			for _, op := range x.operations(t) {
				req := value.Obj(op["request"])
				if stage == "before-first-push" && value.Obj(req["expected"])["base_head"] != updated || op["status"] != "verified" {
					t.Fatal("stale target in initial publication", req)
				}
			}
			if initialReport(status)["base"] != updated {
				t.Fatal("draft verified against stale target", initialReport(status))
			}
		})
	}
}
