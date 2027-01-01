package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestStandalonePublicationRetainsLostEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, scenario := range []string{"draft-recover", "draft-competing", "draft-stale", "draft-denied", "draft-ambiguous", "draft-wrong-actor", "recover", "decision-recover", "decision-changed", "decision-extra", "metadata-changed", "moved-target", "permission-lost", "unrelated-pending"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			const pr = "https://github.com/o/r/pull/1"
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			loc, dir := storage.Locations{Home: t.TempDir()}, t.TempDir()
			journal, err := publication.New(loc, dir)
			if err != nil {
				t.Fatal(err)
			}
			var sends, repoReads atomic.Int32
			draft := strings.HasPrefix(scenario, "draft-")
			tip := strings.Repeat("d", 40)
			title := "original"
			body := "original body"
			discussion, edit := decisionExample(pr)
			captured := descriptionContext(github.Pull{URL: pr, Head: head, Base: base, BaseTip: base, Title: title, Body: "original body"})
			if scenario == "metadata-changed" {
				title = "edited while drafting"
			}
			api := decisionAPI(func(ctx context.Context, method, route string, payload value.Map) (any, error) {
				switch route {
				case "repos/o/r/issues/1/comments?per_page=100&page=1":
					if scenario == "decision-changed" {
						return []any{}, nil
					}
					return discussion["comments"], nil
				case "repos/o/r/pulls/1/reviews?per_page=100&page=1", "repos/o/r/pulls/1/comments?per_page=100&page=1":
					return []any{}, nil
				case "graphql":
					connection := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": head, "reviewThreads": connection}}}}, nil
				case "user":
					return value.Map{"id": 1, "login": "owner"}, nil
				case "repos/o/r/pulls":
					if method != "POST" || !draft || !value.Equal(payload, value.Map{"head": "part", "base": "main", "title": "Split part", "body": "Details", "draft": true}) {
						return nil, errors.New("unexpected draft")
					}
					sends.Add(1)
					return nil, errors.New("response lost")
				case "repos/o/r/git/ref/heads/part":
					if scenario == "draft-stale" {
						return value.Map{"object": value.Map{"sha": head}}, nil
					}
					return value.Map{"object": value.Map{"sha": tip}}, nil
				case "repos/o/r/pulls?state=all&head=o%3Apart&per_page=100&page=1":
					rows := []any{value.Map{"state": "closed", "id": 12}}
					if scenario == "draft-competing" || sends.Load() > 0 {
						d := handlerPull(tip)
						d["number"], d["id"], d["html_url"], d["title"], d["body"] = 2, 23, "https://github.com/o/r/pull/2", "Split part", "Details"
						value.Obj(d["head"])["ref"] = "part"
						if scenario == "draft-wrong-actor" {
							value.Obj(d["user"])["id"] = 2
						}
						rows = append(rows, d)
						if scenario == "draft-ambiguous" {
							rows = append(rows, d)
						}
					}
					return rows, nil
				case "repos/o/r":
					if repoReads.Add(1) > 1 && scenario == "permission-lost" {
						return value.Map{"permissions": value.Map{"pull": false, "push": false}}, nil
					}
					return value.Map{"default_branch": "main", "permissions": value.Map{"pull": true, "push": scenario != "draft-denied"}}, nil
				case "repos/o/r/git/ref/heads/main":
					target := base
					if scenario == "moved-target" {
						target = strings.Repeat("c", 40)
					}
					return value.Map{"object": value.Map{"sha": target}}, nil
				case "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case "repos/o/r/pulls/1":
					if method == "PATCH" {
						sends.Add(1)
						operations, err := journal.Operations(pr)
						if err != nil || len(operations) != 1 || operations[0]["status"] != "pending" || !value.Equal(value.Obj(value.Obj(operations[0]["request"])["approved"])["fields"], payload) {
							return nil, errors.Join(err, errors.New("missing original durable publication intent at send"))
						}
						if payload["body"] != nil {
							body = value.String(payload["body"])
						} else {
							title = value.String(payload["title"])
						}
						return nil, errors.New("lost response after applying exact edit")
					}
					return value.Merge(handlerPull(head), value.Map{"title": title, "body": body}), nil
				default:
					return nil, fmt.Errorf("unexpected GitHub call %s %s", method, route)
				}
			})
			if scenario == "unrelated-pending" {
				fixture := &publication.GitHubPublisher{API: api, Authorize: func(context.Context, string, value.Map) error { return nil }}
				expected, approved, err := fixture.Prepare(ctx, value.Map{"pr": pr, "head": head, "kind": "edit-pr", "fields": value.Map{"title": "unrelated"}})
				if err != nil {
					t.Fatal(err)
				}
				prepared, err := journal.Prepare(ctx, "edit-pr", pr, expected, approved)
				if err != nil {
					t.Fatal(err)
				}
				path := value.String(prepared["operation"])
				prepared["status"] = "pending"
				prepared["intent"] = value.Map{"operation_id": prepared["operation_id"], "request_hash": prepared["request_hash"]}
				delete(prepared, "operation")
				if err := storage.Write(path, prepared); err != nil {
					t.Fatal(err)
				}
			}
			runner := func(ctx context.Context, id string, input plugin.Input) (value.Map, error) {
				control, err := tasks.OpenWorkflow(loc, id, dir)
				if err != nil {
					return nil, err
				}
				engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Lifecycle: control}
				runtime := Runtime{Engine: engine, Repository: engine.Repository, Locations: loc, Directory: dir, PR: pr, API: api}
				runtime.Bind()
				request := Request{ID: id, Invocation: config.Invocation{Skill: input.Skill, Instructions: input.Request, Options: input.Options}, Inputs: input.Inputs, ValidationProfile: input.SelectedValidation}
				out, err := engine.Execute(ctx, request)
				return value.Obj(value.Clone(out)), err
			}
			manager, err := plugin.New(ctx, loc, runner)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = manager.Close(context.Background()) })
			payload := value.Map{"pr": pr, "kind": "edit-pr", "description_context": captured, "head": head, "base": base, "target": base, "fields": value.Map{"title": "accepted"}}
			if draft {
				payload = value.Map{"kind": "create-draft-pr", "pr": pr, "head": head, "base": base, "target": base, "head_branch": "part", "base_branch": "main", "branch_sha": tip, "base_sha": base, "title": "Split part", "body": "Details"}
			}
			if strings.HasPrefix(scenario, "decision-") {
				payload, err = decisionEdit(github.Pull{URL: pr, Head: head, Base: base, BaseTip: base, Title: title, Body: body}, discussion, edit)
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "decision-extra" {
					value.Obj(payload["fields"])["title"] = "unexpected"
				}
			}
			accepted, err := manager.Start(ctx, plugin.Input{Skill: publishSkill, PR: pr, Directory: dir, Request: "Publish the supplied exact PR edit", Inputs: value.Map{"publication": payload}})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			first, err := manager.Wait(ctx, id, 10*time.Second)
			if err != nil || first["state"] != "failed" {
				t.Fatal(first, err)
			}
			if scenario != "recover" && scenario != "decision-recover" && scenario != "draft-recover" && scenario != "draft-ambiguous" && scenario != "draft-wrong-actor" {
				if sends.Load() != 0 {
					t.Fatal("stale or uncertain authority sent a mutation", first)
				}
				return
			}
			if sends.Load() != 1 || !strings.Contains(value.String(first["error"]), "publication_uncertain") {
				t.Fatal(first, sends.Load())
			}
			if _, err = manager.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
			final, err := manager.Wait(ctx, id, 10*time.Second)
			if scenario == "draft-ambiguous" || scenario == "draft-wrong-actor" {
				if err != nil || final["state"] != "failed" || sends.Load() != 1 {
					t.Fatal(final, err, sends.Load())
				}
				return
			}
			if err != nil || final["state"] != "succeeded" || sends.Load() != 1 {
				t.Fatal(final, err, sends.Load())
			}
			result := value.Obj(value.Obj(value.Obj(final["result"])["report"])["publication"])
			if result["status"] != "verified" || result["reused"] != true {
				t.Fatal(result)
			}
		})
	}
}

func TestMergeReviewAdmissionRejectsMutatingConfiguredStages(t *testing.T) {
	t.Parallel()
	engine := &Engine{}
	for _, call := range []config.Invocation{{Skill: publishSkill}, {Skill: postReviewSkill}, {Skill: "dk-workflows:dk-pr-fix"}, {Skill: "test:custom", Role: "implementation"}} {
		if err := validateMergeReviewer(engine, call); err == nil {
			t.Fatal("merge review admitted a mutating assignment", call)
		}
	}
	if err := validateMergeReviewer(engine, config.Invocation{Skill: "test:read-only", Role: "reviewer"}); err != nil {
		t.Fatal(err)
	}
}

func TestMergeReviewRetainsCleanIndependentVerification(t *testing.T) {
	t.Parallel()
	fixture := newFinalizerProofFixture(t)
	r := fixture.runtime
	ctx := context.Background()
	git := func(args ...string) string {
		t.Helper()
		raw, err := tasks.Git(ctx, r.Directory, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("add", "parser.go", "other.go")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "-qm", "Fixture for read-only merge review")
	r.PR = "https://github.com/o/r/pull/9"
	head, base := git("rev-parse", "HEAD"), strings.Repeat("b", 40)
	title := "Original"
	r.API = decisionAPI(func(_ context.Context, method, route string, payload value.Map) (any, error) {
		switch {
		case method == "GET" && route == "repos/o/r/pulls/9":
			return value.Merge(handlerPull(head), value.Map{"html_url": r.PR, "number": 9, "draft": false, "title": title, "body": "Original body"}), nil
		case method == "GET" && route == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case method == "GET" && route == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case method == "GET" && (strings.HasPrefix(route, "repos/o/r/issues/9/comments?") || strings.HasPrefix(route, "repos/o/r/pulls/9/comments?") || strings.HasPrefix(route, "repos/o/r/pulls/9/reviews?")):
			return []any{}, nil
		case method == "POST" && route == "graphql" && strings.Contains(value.String(payload["query"]), "reviewThreads"):
			thread := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": head, "reviewThreads": thread}}}}, nil
		default:
			return nil, fmt.Errorf("unexpected or mutating GitHub call %s %s", method, route)
		}
	})
	settings, err := r.Engine.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(settings, value.Map{"schema_version": 1, "skill_defaults": value.Map{configuredReviewersSkill: value.Map{"options": value.Map{
		"reviewers": []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	fixture.inspect = func(request Request, report value.Map) {
		if request.Role != "reviewer" || request.Inputs["analysis_only"] != true {
			t.Fatal("merge reviewer lost the read-only role", request)
		}
		report["blockers"] = []any{}
		if strings.HasSuffix(request.ID, "/verify") {
			report["verified"], report["review_digest"] = true, request.Inputs["review_digest"]
		} else if !strings.Contains(request.Invocation.Instructions, "Review the pinned published source for merge.") || strings.Count(request.Invocation.Instructions, "Governing simplification contract") != 1 {
			t.Fatal("merge instructions missing at reviewer leaf")
		}
	}
	request := Request{ID: "merge", Invocation: config.Invocation{Skill: publishSkill}, Inputs: value.Map{}}
	approved := value.Map{"head": head, "base": base, "target": base}
	proof, err := r.cleanMergeReview(ctx, request, approved)
	if err != nil || !value.Text(proof["verification"]) || len(fixture.calls) != 2 {
		t.Fatal(proof, err, fixture.calls)
	}
	reused, err := r.cleanMergeReview(ctx, request, approved)
	if err != nil || !value.Equal(reused, proof) {
		t.Fatal(reused, proof, err)
	}
	for id, calls := range fixture.calls {
		if calls != 1 {
			t.Fatal("repeated reusable clean review or independent verification", id, calls)
		}
	}
	originalSettings, err := storage.Read(settings)
	if err != nil {
		t.Fatal(err)
	}
	changed := value.Merge(originalSettings, value.Map{"skill_defaults": value.Map{incomingReviewSkill: value.Map{"options": value.Map{
		"simplification": value.Map{"enabled": true, "reviewer": value.Map{"skill": "dk-workflows:dk-plain-english", "required": true}},
	}}}})
	if err := storage.Write(settings, changed); err != nil {
		t.Fatal(err)
	}
	extra, err := r.mergeReviewers()
	if err != nil || len(extra) != 1 {
		t.Fatal(extra, err)
	}
	groups, err := config.Groups(extra[0].Options["reviewers"])
	if err != nil || len(groups) != 2 || groups[1][0].Skill != "dk-workflows:dk-plain-english" {
		t.Fatal(groups, err)
	}
	updated, err := r.mergeReviewSource(ctx, request, approved, extra)
	if err != nil || updated == proof["source"] {
		t.Fatal("changed simplification did not invalidate review", err)
	}
	if err := storage.Write(settings, originalSettings); err != nil {
		t.Fatal(err)
	}
	title = "Changed publication source"
	stages, err := r.mergeReviewers()
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := r.mergeReviewSource(ctx, request, approved, stages)
	if err != nil || refreshed == proof["source"] {
		t.Fatal("changed PR metadata failed to invalidate review", refreshed, proof, err)
	}
}

func TestPublicationPayloadDefaultsForNullFields(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ raw, allowed, changed value.Map }{
		{value.Map{"kind": "merge-pr", "method": nil}, value.Map{"method": "squash"}, value.Map{"method": "rebase"}},
		{value.Map{"kind": "post-review", "body": nil, "event": nil}, value.Map{"body": "", "event": "COMMENT"}, value.Map{"event": "APPROVE"}},
		{value.Map{"kind": "post-review", "body": nil}, value.Map{"body": ""}, value.Map{"body": "different"}},
	} {
		approved := value.Merge(test.raw, test.allowed)
		if !publicationPayloadMatches(test.raw, approved) || publicationPayloadMatches(test.raw, value.Merge(approved, test.changed)) {
			t.Fatal("incorrect null or default handling", test)
		}
	}
}

func TestMergeReviewRequiresConfiguredCoverage(t *testing.T) {
	t.Parallel()
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}, Repository: "github.com/o/r"}
	if _, err := r.mergeReviewers(); err == nil {
		t.Fatal("implicit simplification alone established clean review coverage")
	}
}
