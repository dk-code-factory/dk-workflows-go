package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// This fixture exercises the managed proof service with an in-memory semantic
// worker. It does not admit a development request, create a PR, run a provider,
// prepare commits or execute validation tools.
type finalizerProofFixture struct {
	runtime          *Runtime
	worker           *ManagedWorker
	calls            map[string]int
	inspect          func(Request, value.Map)
	failVerification bool
}

func newFinalizerProofFixture(t *testing.T) *finalizerProofFixture {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	store, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/9", "")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if _, err := tasks.Git(context.Background(), directory, "init", "--quiet", "--template="); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"parser.go", "other.go"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("package parser\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resource := filepath.Join(t.TempDir(), "worker-contract")
	if err := os.WriteFile(resource, []byte("in-memory semantic worker v1"), 0600); err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: loc}
	f := &finalizerProofFixture{calls: map[string]int{}}
	definition := LeafDefinition{Store: store, Config: loader, Repository: "github.com/o/r", Directory: directory, ReadOnly: true, Execution: func(Request) (value.Map, error) {
		return value.Map{"provider": "codex", "model": "component-worker", "contract": "in-memory-v1"}, nil
	}}
	f.worker = &ManagedWorker{Store: store, Start: tasks.StartOptions{Run: "component", Cycle: "original"}, Spec: func(ctx context.Context, request Request) (value.Map, error) {
		return definition.spec(ctx, request, resource)
	}}
	f.worker.Worker = workerFunc(func(_ context.Context, request Request) (Outcome, error) {
		f.calls[request.ID]++
		report := value.Map{"complete": true, "findings": []any{}, "concerns": []any{}, "evidence": []any{"parser.go"}, "fields": value.Map{"title": "Return the requested answer", "body": "Fixes #7\n"}}
		if request.Role == "feedback-assessor" {
			report = feedbackReport(value.String(value.Obj(request.Inputs["feedback_item"])["id"]), "answered")
		}
		if request.Role == "finalizer-verifier" {
			report = value.Map{"complete": true, "verified": !f.failVerification, "candidate_digest": request.Inputs["candidate_digest"], "references": []any{"parser.go"}, "evidence": []any{"parser.go"}, "findings": []any{}, "concerns": []any{}}
		}
		if f.inspect != nil {
			f.inspect(request, report)
		}
		if request.Validate != nil {
			if err := request.Validate(report); err != nil {
				return Outcome{ID: request.ID}, err
			}
		}
		report = completionFixtureReport(report)
		raw, err := value.Canonical(report)
		if err != nil {
			return Outcome{}, err
		}
		return recordManagedFixture(t, store, request, Outcome{ID: request.ID, Complete: true, Report: report, Original: raw, NativeReceipt: value.Map{"text": string(raw), "cost": value.Map{"status": "completed"}}}), nil
	})
	f.runtime = &Runtime{Locations: loc, Repository: "github.com/o/r", Directory: directory, Engine: &Engine{Config: loader, Repository: "github.com/o/r", Worker: f.worker}}
	return f
}

func (f *finalizerProofFixture) prove(ctx context.Context, request Request) (value.Map, Outcome, error) {
	out, err := f.runtime.Engine.execute(ctx, request, nil)
	if err != nil {
		return nil, out, err
	}
	return f.runtime.verifySemanticOutput(ctx, request, out, "Check the selected producer contract.")
}

func descriptionComponentRequest() Request {
	paths := []string{"parser.go"}
	inputs := []string{"description_current"}
	return Request{ID: "description/work", Role: "drafting", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-description", Instructions: descriptionTitleRule, Options: value.Map{"update_title": true, "update_body": true}, Behavior: value.Map{"default": value.Map{"override": descriptionBehaviorRule}}}, Inputs: value.Map{"description_current": value.Map{"title": "Original", "body": "Fixes #7\n"}}, Binding: &StageBinding{Paths: &paths, Inputs: &inputs}}
}

func TestFinalizerProofSelectedContractAndIndependentVerification(t *testing.T) {
	t.Parallel()
	for _, verified := range []bool{false, true} {
		name := "rejected"
		if verified {
			name = "verified"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFinalizerProofFixture(t)
			f.failVerification = !verified
			seen := false
			f.inspect = func(request Request, report value.Map) {
				if request.Role != "finalizer-verifier" {
					return
				}
				seen = true
				contract := value.Obj(request.Inputs["producer_contract"])
				invocation := value.Obj(contract["invocation"])
				behavior := value.Obj(contract["behavior"])
				if request.Invocation.Skill != "" || !strings.Contains(request.Invocation.Instructions, "Independently check the candidate against producer_contract") || invocation["skill"] != "dk-workflows:dk-pr-description" || invocation["instructions"] != descriptionTitleRule || behavior["effective"] != descriptionBehaviorRule || behavior["fingerprint"] != value.Hash([]byte(descriptionBehaviorRule)) || value.Obj(contract["options"])["update_title"] != true || value.Obj(request.Inputs["candidate"])["fields"] == nil {
					t.Fatal("verifier lost selected producer criteria", request)
				}
			}
			proof, _, err := f.prove(context.Background(), descriptionComponentRequest())
			if !seen || verified && (err != nil || len(proof) == 0) || !verified && (err == nil || proof != nil) {
				t.Fatal(proof, err, seen)
			}
		})
	}
}

func TestFinalizerProofRestartAndScopedFreshness(t *testing.T) {
	t.Parallel()
	f := newFinalizerProofFixture(t)
	request := descriptionComponentRequest()
	proof, _, err := f.prove(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.worker.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(f.calls)
	f.worker.Store = &tasks.Store{Root: f.worker.Store.Root, Subject: f.worker.Store.Subject}
	for i := 0; i < 2; i++ {
		if err := f.runtime.validateSemanticProof(context.Background(), proof); err != nil {
			t.Fatal("reopened proof rejected", err)
		}
		if _, _, err := f.prove(context.Background(), request); err != nil || !value.Equal(calls, f.calls) {
			t.Fatal("reopen repeated semantic work", err, calls, f.calls)
		}
	}
	if err := os.WriteFile(filepath.Join(f.runtime.Directory, "other.go"), []byte("package unrelated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.runtime.validateSemanticProof(context.Background(), proof); err != nil {
		t.Fatal("unconsumed source revoked proof", err)
	}
	if err := os.WriteFile(filepath.Join(f.runtime.Directory, "parser.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.runtime.validateSemanticProof(context.Background(), proof); err == nil || !strings.Contains(err.Error(), "consumed inputs changed") {
		t.Fatal("changed selected source retained proof", err)
	}
	after, err := f.worker.Store.Read()
	if err != nil || !value.Equal(before["runs"], after["runs"]) || !value.Equal(before["entries"], after["entries"]) || !value.Equal(calls, f.calls) {
		t.Fatal("proof inspection changed original work or allowances", err)
	}
}

func TestFinalizerProofDescriptionMetadataRefreshReusesReply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFinalizerProofFixture(t)
	r := f.runtime
	r.PR = "https://github.com/o/r/pull/9"
	commit := func(message string) string {
		t.Helper()
		if _, err := tasks.Git(ctx, r.Directory, "-c", "user.name=Fixture", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "--allow-empty", "-qm", message); err != nil {
			t.Fatal(err)
		}
		oid, err := tasks.Git(ctx, r.Directory, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(oid))
	}
	base, head := commit("target"), commit("candidate")
	pull := handlerPull(head)
	value.Obj(pull["base"])["sha"] = base
	pull["number"], pull["html_url"] = 9, r.PR
	pull["title"], pull["body"] = "Original", "Fixes #7\n"
	comment := value.Map{"id": 101, "body": "Please explain this change.", "html_url": r.PR + "#issuecomment-101", "user": value.Map{"login": "reviewer"}}
	r.API = decisionAPI(func(_ context.Context, method, path string, input value.Map) (any, error) {
		switch method + " " + path {
		case "GET repos/o/r/pulls/9":
			return value.Clone(pull), nil
		case "GET repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case "GET repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "GET repos/o/r/issues/9/comments?per_page=100&page=1":
			return []any{comment}, nil
		case "GET repos/o/r/pulls/9/reviews?per_page=100&page=1", "GET repos/o/r/pulls/9/comments?per_page=100&page=1":
			return []any{}, nil
		case "POST graphql":
			if strings.Contains(value.String(input["query"]), "reviewThreads(first:") {
				connection := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
				pr := value.Map{"url": r.PR, "headRefOid": head, "reviewThreads": connection}
				return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": pr}}}, nil
			}
		}
		return nil, fmt.Errorf("unexpected feedback API request: %s %s", method, path)
	})
	r.Engine.BeforeLeaf = r.RefreshStageContext

	description := descriptionComponentRequest()
	description.Inputs["description_feedback"] = []any{}
	*description.Binding.Inputs = append(*description.Binding.Inputs, "description_feedback")
	reply := Request{ID: "reply/finalizer", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-reply"}, Binding: &StageBinding{Paths: description.Binding.Paths}, Inputs: value.Map{}}
	policy, err := r.feedbackPolicy(reply.Invocation.Skill, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	coordinator := feedbackCoordinator{
		execute: func(ctx context.Context, request Request) (Outcome, error) {
			return r.Engine.execute(ctx, request, nil)
		},
		verify: r.verifySemanticOutput,
	}
	proveReply := func(ctx context.Context) value.Map {
		t.Helper()
		items, err := r.currentFeedbackItems(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("expected one current feedback item: %v, %v", items, err)
		}
		out, err := coordinator.run(ctx, reply, true, policy, items)
		answers := value.List(out.Report["feedback_answers"])
		if err != nil || !out.Complete || len(answers) != 1 {
			t.Fatalf("expected one verified reply: %v, %v", out, err)
		}
		return value.Obj(value.Obj(answers[0])["proof"])
	}
	firstDescription, _, err := f.prove(ctx, description)
	if err != nil {
		t.Fatal(err)
	}
	firstReply := proveReply(ctx)

	pull["body"] = "Fixes #7\n\nMaintainer notes."
	if err := r.validateSemanticProof(ctx, firstDescription); err == nil || !strings.Contains(err.Error(), "consumed inputs changed") {
		t.Fatalf("old description proof survived external metadata edit: %v", err)
	}
	retry := tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
	refreshed, _, err := f.prove(retry, description)
	if err != nil {
		t.Fatal(err)
	}
	assignment, _, err := r.validatedSemanticOutput(ctx, refreshed)
	if err != nil || !value.Equal(value.Obj(value.Obj(assignment["inputs"])["description_current"])["body"], pull["body"]) {
		t.Fatalf("refreshed description proof did not consume the external edit: %v, %v", assignment, err)
	}
	if secondReply := proveReply(retry); !value.Equal(firstReply, secondReply) {
		t.Fatalf("metadata edit changed the unchanged reply proof: %v, %v", firstReply, secondReply)
	}
	if err := r.validateSemanticProof(ctx, firstReply); err != nil {
		t.Fatalf("unchanged reply proof lost authority: %v", err)
	}
	replyID := reply.ID + "/feedback-item/" + value.MustDigest("comments:101")
	wantCalls := map[string]int{
		description.ID: 2,
		description.ID + "/finalizer-verification": 2,
		replyID:                             1,
		replyID + "/finalizer-verification": 1,
	}
	if !value.Equal(f.calls, wantCalls) {
		t.Fatalf("unexpected producer or verifier calls: got %v, want %v", f.calls, wantCalls)
	}
}

func TestFinalizerProofCannotBorrowAnotherProducer(t *testing.T) {
	t.Parallel()
	f := newFinalizerProofFixture(t)
	first := descriptionComponentRequest()
	proof, _, err := f.prove(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = "another-description/work"
	other, _, err := f.prove(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	proof["verification"] = other["verification"]
	if err := f.runtime.validateSemanticProof(context.Background(), proof); err == nil || !strings.Contains(err.Error(), "not bound to this producer") {
		t.Fatal("another successful assignment verified original producer", err)
	}
}

func TestFinalizerProofRejectsMissingManagedAuthority(t *testing.T) {
	t.Parallel()
	f := newFinalizerProofFixture(t)
	_, err := f.runtime.semanticProof(context.Background(), descriptionComponentRequest(), Outcome{Complete: true})
	if err == nil {
		t.Fatal("complete report supplied native authority")
	}
	f.runtime.Engine.Worker = workerFunc(func(context.Context, Request) (Outcome, error) { return Outcome{}, errors.New("must not execute") })
	if err := f.runtime.validateSemanticProof(context.Background(), value.Map{"version": 1, "producer": value.Map{}, "verification": value.Map{}}); err == nil {
		t.Fatal("unmanaged worker validated proof")
	}
}

func TestFinalizerProofRejectsDamagedReferences(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing", "version", "extra field", "native hash", "fingerprint", "unfinished"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			f := newFinalizerProofFixture(t)
			proof, _, err := f.prove(context.Background(), descriptionComponentRequest())
			if err != nil {
				t.Fatal(err)
			}
			ref := value.Obj(proof["producer"])
			switch damage {
			case "missing":
				proof = nil
			case "version":
				proof["version"] = 2
			case "extra field":
				ref["unrecognized"] = true
			case "native hash":
				value.Obj(ref["native"])["hash"] = strings.Repeat("0", 64)
			case "fingerprint":
				ref["fingerprint"] = strings.Repeat("0", 64)
			case "unfinished":
				// Starting an explicit refresh leaves an actual retained claim.
				request := descriptionComponentRequest()
				request.Inputs["description_current"] = value.Map{"title": "Changed", "body": "Fixes #7\n"}
				_, captured, _, err := f.worker.prepare(context.Background(), request)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.worker.Store.Start(context.Background(), captured, tasks.StartOptions{Run: "component", Cycle: "refresh", Refresh: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.runtime.validateSemanticProof(context.Background(), proof); err == nil {
				t.Fatal("damaged or unfinished proof accepted", damage)
			}
		})
	}
}

func TestFeedbackPrivateOmissionRetainsManagedProofOnRestart(t *testing.T) {
	t.Parallel()
	f := newFinalizerProofFixture(t)
	f.inspect = func(request Request, report value.Map) {
		if request.Role == "feedback-assessor" {
			report["disposition"] = "no_reply"
			report["reason"] = "The reviewers are discussing a benchmark with each other; the author owes no response."
			delete(report, "answer")
		}
	}
	paths := []string{"parser.go"}
	request := Request{ID: "reply/finalizer", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-reply"}, Binding: &StageBinding{Paths: &paths}, Inputs: value.Map{}}
	policy, err := f.runtime.feedbackPolicy(request.Invocation.Skill, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	coordinator := feedbackCoordinator{
		execute: func(ctx context.Context, child Request) (Outcome, error) {
			return f.runtime.Engine.execute(ctx, child, nil)
		},
		verify: f.runtime.verifySemanticOutput,
	}
	items := []value.Map{{"id": "comments:101", "body": "@other-reviewer, please check the benchmark."}}
	first, err := coordinator.run(context.Background(), request, true, policy, items)
	if err != nil || !first.Complete || len(value.List(first.Report["feedback_answers"])) != 0 || len(value.List(first.Report["feedback_assessments"])) != 1 {
		t.Fatal("private omission produced a public answer or lost verification", first, err)
	}
	before, err := f.worker.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(f.calls)
	f.worker.Store = &tasks.Store{Root: f.worker.Store.Root, Subject: f.worker.Store.Subject}
	for i := 0; i < 2; i++ {
		out, err := coordinator.run(context.Background(), request, true, policy, items)
		if err != nil || !out.Complete || !value.Equal(first.Report["feedback_assessments"], out.Report["feedback_assessments"]) || !value.Equal(calls, f.calls) || len(value.List(out.Report["feedback_answers"])) != 0 {
			t.Fatal("reopened private omission replayed or became publishable", err, calls, f.calls)
		}
		for _, raw := range value.List(out.Report["feedback_assessments"]) {
			if err := f.runtime.validateSemanticProof(context.Background(), value.Obj(raw)); err != nil {
				t.Fatal("reopened omission lost managed verification", err)
			}
		}
	}
	after, err := f.worker.Store.Read()
	if err != nil || !value.Equal(before, after) {
		t.Fatal("private omission restart changed original results or allowances", err)
	}
}
