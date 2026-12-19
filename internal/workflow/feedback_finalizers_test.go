package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type feedbackFixture struct {
	x                                                                                    *initialFixture
	comments, inline, reviews                                                            []any
	resolved, loseReply, failVerification, failAnswerVerification, failReplyVerification bool
	replies, resolutions, edits                                                          int
}

func feedbackGitContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func newFeedbackFixture(t *testing.T) *feedbackFixture {
	t.Helper()
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(gitConfig, nil, 0644); err != nil {
		t.Fatal(err)
	}
	actualGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'" }
	// Keep the managed request environment free of routing overrides. Only the
	// real Git fixture subprocess reads the isolated empty global/system config.
	gitBin := t.TempDir()
	shim := "#!/bin/sh\nGIT_CONFIG_GLOBAL=" + quote(gitConfig) + " GIT_CONFIG_NOSYSTEM=1 exec " + quote(actualGit) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(gitBin, "git"), []byte(shim), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", gitBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	x := smallFixFixture(t, "ci")
	x.f.observationTimeout = feedbackObservationLimit
	if feedbackObservationLimit > 120*time.Second && runtime.GOOS == "darwin" {
		x.f.observationTimeout = 590 * time.Second
	}
	if deadline, ok := t.Deadline(); ok {
		if remaining := time.Until(deadline) - 5*time.Second; remaining < x.f.observationTimeout {
			x.f.observationTimeout = remaining
		}
	}
	x.ci = nil
	x.f.inputs["feedback_bindings"] = value.Map{"thread:TH1": value.Map{"paths": []any{"first.go"}}, "comments:101": value.Map{"paths": []any{"first.go"}}, "reviews:201": value.Map{"paths": []any{"first.go"}}}
	f := &feedbackFixture{x: x}
	f.comments = []any{value.Map{"id": 101, "body": "General: return two.", "html_url": "https://github.com/o/r/pull/9#issuecomment-101", "user": value.Map{"login": "reviewer"}, "created_at": "2026-12-18T00:00:00Z", "updated_at": "2026-12-18T00:00:00Z", "submitted_at": "2026-12-18T00:00:00Z"}}
	f.reviews = []any{value.Map{"id": 201, "body": "Review body: return two.", "html_url": "https://github.com/o/r/pull/9#pullrequestreview-201", "user": value.Map{"login": "reviewer"}, "created_at": "2026-12-18T00:00:00Z", "updated_at": "2026-12-18T00:00:00Z", "submitted_at": "2026-12-18T00:00:00Z"}}
	f.inline = []any{value.Map{"id": 301, "body": "Inline: return two.", "html_url": "https://github.com/o/r/pull/9#discussion_r301", "path": "first.go", "user": value.Map{"login": "reviewer"}, "created_at": "2026-12-18T00:00:00Z", "updated_at": "2026-12-18T00:00:00Z", "submitted_at": "2026-12-18T00:00:00Z"}}
	base := x.f.apiOverride
	x.f.apiOverride = func() github.API {
		api := base()
		return issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			if method == "GET" && path == "user" {
				return value.Map{"id": 7, "login": "owner"}, nil
			}
			if method == "GET" && strings.HasPrefix(path, "repos/o/r/issues/9/comments?") {
				return value.Clone(f.comments), nil
			}
			if method == "GET" && strings.HasPrefix(path, "repos/o/r/pulls/9/reviews?") {
				return value.Clone(f.reviews), nil
			}
			if method == "GET" && strings.HasPrefix(path, "repos/o/r/pulls/9/comments?") {
				return value.Clone(f.inline), nil
			}
			if method == "PATCH" && path == "repos/o/r/pulls/9" {
				f.edits++
				for key, field := range body {
					x.created[key] = field
				}
				return value.Clone(x.created), nil
			}
			if method == "POST" && (path == "repos/o/r/pulls/9/comments/301/replies" || path == "repos/o/r/issues/9/comments") {
				f.replies++
				id := 400 + f.replies
				comment := value.Map{"id": id, "body": body["body"], "html_url": fmt.Sprintf("https://github.com/o/r/pull/9#issuecomment-%d", id), "user": value.Map{"login": "owner"}, "created_at": "2026-12-18T00:00:00Z", "updated_at": "2026-12-18T00:00:00Z", "submitted_at": "2026-12-18T00:00:00Z"}
				if strings.Contains(path, "/replies") {
					comment["in_reply_to_id"] = 301
					f.inline = append(f.inline, comment)
				} else {
					f.comments = append(f.comments, comment)
				}
				if f.loseReply {
					f.loseReply = false
					return nil, errors.New("reply response lost after send")
				}
				return value.Clone(comment), nil
			}
			if method == "POST" && path == "graphql" && !strings.Contains(value.String(body["query"]), "requiredStatusChecks") {
				query := value.String(body["query"])
				if strings.Contains(query, "resolveReviewThread") {
					f.resolutions++
					f.resolved = true
					return value.Map{"data": value.Map{"resolveReviewThread": value.Map{"thread": value.Map{"id": "TH1", "isResolved": true}}}}, nil
				}
				head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
				if err != nil {
					return nil, err
				}
				pull := value.Map{"url": "https://github.com/o/r/pull/9", "headRefOid": head}
				if !strings.Contains(query, "reviewThreads(first:") {
					return value.Map{"data": value.Map{"node": value.Map{"id": "TH1", "isResolved": f.resolved, "pullRequest": pull, "comments": value.Map{"nodes": []any{value.Map{"databaseId": 301}}}}}}, nil
				}
				comments := []any{}
				for _, raw := range f.inline {
					comment := value.Obj(raw)
					comments = append(comments, value.Map{"id": fmt.Sprint(comment["id"]), "databaseId": comment["id"], "body": comment["body"], "url": comment["html_url"], "updatedAt": comment["updated_at"], "author": comment["user"]})
				}
				thread := value.Map{"id": "TH1", "isResolved": f.resolved, "isOutdated": false, "path": "first.go", "comments": value.Map{"nodes": comments, "pageInfo": value.Map{"hasNextPage": false}}}
				threads := []any{}
				if len(f.inline) != 0 {
					threads = append(threads, thread)
				}
				pull["reviewThreads"] = value.Map{"nodes": threads, "pageInfo": value.Map{"hasNextPage": false}}
				return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": pull}}}, nil
			}
			return api.Call(ctx, method, path, body)
		})
	}
	x.f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"skill": "dk-workflows:dk-pr-feedback-address"},
		value.Map{"instructions": "Independently review current implementation.", "role": "reviewer"},
	}, []any{
		value.Map{"skill": "dk-workflows:dk-commit-split"},
		value.Map{"skill": "dk-workflows:dk-pr-description"},
		value.Map{"skill": "dk-workflows:dk-pr-feedback-reply"},
		value.Map{"skill": "dk-workflows:dk-pr-publish"},
	})
	previous := x.f.semanticReport
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if previous != nil {
			report = previous(id, report)
		}
		inputs := value.Obj(x.f.observed[id]["inputs"])
		if strings.HasSuffix(id, "/finalizer-verification") {
			report["verified"], report["candidate_digest"], report["references"] = !(f.failVerification && strings.Contains(id, "/finalizers/") || f.failAnswerVerification && value.Obj(inputs["feedback_item"]) != nil || f.failReplyVerification && strings.Contains(id, "/finalizers/2/feedback-item/")), inputs["candidate_digest"], []any{"first.go", "source feedback"}
		} else if item := value.Obj(inputs["feedback_item"]); item != nil {
			data, _ := os.ReadFile(filepath.Join(x.f.last.Directory, "first.go"))
			report["feedback_id"], report["reason"], report["references"] = item["id"], "Checked actual source and regression expectation.", []any{"first.go", item["url"]}
			if string(data) != fixedAnswer {
				report["disposition"] = "actionable"
				report["findings"] = []any{value.Map{"path": "first.go", "description": "Return two: " + value.String(item["id"])}}
			} else {
				report["disposition"], report["answer"] = "answered", "Addressed: "+value.String(item["id"])
			}
		} else if inputs["commit_series"] != nil {
			report["series_digest"] = inputs["series_digest"]
		} else if inputs["description_feedback"] != nil {
			report["fields"] = value.Map{"title": "Return the requested answer", "body": "Return two and preserve regression coverage.\n\nFixes #7\n"}
		}
		return report
	}
	return f
}

// The repair scenarios publish the address controller's verified answers.
// Separate interruption/permission scenarios select the reply finalizer itself.
// Scoped/history scenarios assess the full commit series. Separate repair and
// restart parents keep every complete path within its command bound.
func (f *feedbackFixture) publishAddressedAnswers() {
	fix := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	selected := []any{}
	for _, raw := range value.List(fix["finalizers"]) {
		if skill := value.Obj(raw)["skill"]; skill == "dk-workflows:dk-pr-publish" {
			selected = append(selected, raw)
		}
	}
	fix["finalizers"] = selected
}

func (f *feedbackFixture) selectReplyOnly() {
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["tasks"] = []any{value.Map{"instructions": "Independently review current implementation.", "role": "reviewer"}}
}

func (f *feedbackFixture) startWithCorrectSource() {
	for i := range f.x.f.implementationEffects {
		if f.x.f.implementationEffects[i].Path == "first.go" {
			f.x.f.implementationEffects[i].Content = fixedAnswer
		}
	}
}

func TestFeedbackFinalizersRepairAllLocationsAndPublish(t *testing.T) {
	f := newFeedbackFixture(t)
	f.publishAddressedAnswers()

	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("feedback/finalizer controller did not complete", status["error"], err, f.x.f.calls)
	}
	retained, marshalErr := json.Marshal(status["result"])
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	for _, source := range []string{"General: return two.", "Review body: return two.", "Inline: return two."} {
		if strings.Contains(string(retained), source) {
			t.Fatal("controller outcome duplicated captured feedback instead of retaining its proof reference", source)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.x.f.last.Directory, "first.go"))
	if err != nil || string(data) != fixedAnswer || f.replies != 3 || f.edits != 0 || f.resolutions != 1 || !f.resolved {
		t.Fatal("focused source repair or selected journal effects missing", string(data), err, f.replies, f.edits, f.resolutions)
	}
}

// Keep restart and proof-negative stimuli in a separate real fixture so their
// complete managed path fits the unchanged per-command race/nonrace limits.
func TestFeedbackFinalizersRestartKeepsOriginalAllowancesAndProofs(t *testing.T) {
	f := newFeedbackFixture(t)
	f.publishAddressedAnswers()
	f.comments, f.reviews = []any{}, []any{}
	status, err := f.x.f.run(nil)
	data, readErr := os.ReadFile(filepath.Join(f.x.f.last.Directory, "first.go"))
	if err != nil || readErr != nil || iterationReport(status)["iteration_complete"] != true || string(data) != fixedAnswer || f.x.f.calls[f.x.f.id+"/pr-iteration/own_pr/1"] != 2 || f.replies != 1 || f.edits != 0 || f.resolutions != 1 || !f.resolved {
		t.Fatal("restart fixture did not complete real reviewed repair and inline publication", status["error"], err, readErr, string(data), f.x.f.calls, f.replies, f.resolutions)
	}
	calls := value.Clone(f.x.f.calls)
	manifest, err := f.x.f.last.Effects.Read()
	if err != nil {
		t.Fatal(err)
	}
	status, err = f.x.f.run(&tasks.Continuation{})
	after, readErr := f.x.f.last.Effects.Read()
	if err != nil || readErr != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, f.x.f.calls) || !value.Equal(manifest["runs"], after["runs"]) || f.replies != 1 || f.edits != 0 || f.resolutions != 1 {
		t.Fatal("restart duplicated work/effects or reset consumed allowances", status["error"], err, readErr, calls, f.x.f.calls, f.replies)
	}
	for _, operation := range feedbackJournal(t, f) {
		approved := value.Obj(value.Obj(operation["request"])["approved"])
		if approved["kind"] != "reply-inline" {
			continue
		}
		if err := f.x.f.last.feedbackPayloadMatchesProof(approved); err != nil {
			t.Fatal("completed source-bound answer rejected", err)
		}
		for _, change := range []value.Map{{"parent": 999}, {"path": "another.go"}, {"body": "A different unverified answer"}, {"kind": "reply-comment"}} {
			if err := f.x.f.last.feedbackPayloadMatchesProof(value.Merge(approved, change)); err == nil {
				t.Fatal("verified proof admitted a changed answer target/payload", change)
			}
		}
		if err := f.x.f.last.validateSemanticProof(context.Background(), nil); err == nil {
			t.Fatal("missing required finalizer proof accepted")
		}
		proof := value.Clone(approved["feedback_proof"]).(value.Map)
		value.Obj(value.Obj(proof["producer"])["native"])["hash"] = strings.Repeat("0", 64)
		if err := f.x.f.last.validateSemanticProof(context.Background(), proof); err == nil {
			t.Fatal("changed native answer proof accepted")
		}
	}
}

func TestFeedbackFinalizersRecoverLostReplyWithoutResend(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	f.comments, f.reviews = []any{}, []any{}
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["finalizers"] = value.List(options["finalizers"])[2:]
	f.loseReply = true
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] == true || f.replies != 1 || f.edits != 0 || f.resolutions != 0 || f.resolved {
		t.Fatal("post-send uncertainty not retained", status, err, f.replies, f.resolved)
	}
	calls := value.Clone(f.x.f.calls)
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.edits != 0 || f.resolutions != 1 || !f.resolved || !value.Equal(calls, f.x.f.calls) {
		t.Fatal("lost-response recovery replayed native work or original reply", status["error"], err, f.replies, f.resolutions, calls, f.x.f.calls)
	}
	checkedProof := false
	for _, operation := range feedbackJournal(t, f) {
		approved := value.Obj(value.Obj(operation["request"])["approved"])
		if approved["feedback_identity"] != "thread:TH1" || approved["kind"] != "reply-inline" {
			continue
		}
		checkedProof = true
		proof := value.Obj(approved["feedback_proof"])
		ctx := context.WithValue(context.WithValue(context.Background(), fixRefreshKey{}, true), fixLifecycleKey{}, f.x.f.last.Engine.Lifecycle)
		if err := f.x.f.last.validateSemanticProof(ctx, proof); err != nil {
			t.Fatal("current selected reply finalizer proof rejected", err)
		}
		original := value.Obj(f.inline[0])["body"]
		value.Obj(f.inline[0])["body"] = "Changed relevant author feedback requires a refreshed selected reply answer."
		err := f.x.f.last.validateSemanticProof(ctx, proof)
		value.Obj(f.inline[0])["body"] = original
		if err == nil || !strings.Contains(err.Error(), "consumed inputs changed") {
			t.Fatal("changed feedback retained a stale selected reply finalizer proof", err)
		}
	}
	if !checkedProof {
		t.Fatal("lost-response recovery did not retain the selected inline answer proof")
	}
}

func TestFeedbackFinalizersReplyCannotBorrowAddressSuccess(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.failReplyVerification = true
	status, err := f.x.f.run(nil)
	address := f.x.f.id + "/pr-iteration/own_pr/0/feedback-item/" + value.MustDigest("comments:101")
	reply := f.x.f.id + "/pr-iteration/own_pr/finalizers/2/feedback-item/" + value.MustDigest("comments:101")
	if err != nil || iterationReport(status)["iteration_complete"] == true || f.x.f.calls[address] != 1 || f.x.f.calls[address+"/finalizer-verification"] != 1 || f.x.f.calls[reply+"/finalizer-verification"] != 1 || f.replies != 0 || f.edits != 0 || f.resolved {
		t.Fatal("successful address task satisfied a failed selected reply finalizer", status["error"], err, f.x.f.calls, f.replies, f.edits)
	}
}

func TestFeedbackFinalizersRequiredVerificationBlocksPublication(t *testing.T) {
	for _, failure := range []string{"verification", "unknown-controller", "reply-capability", "producer-contract"} {
		t.Run(failure, func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.startWithCorrectSource()
			checkedContract := false
			switch failure {
			case "verification":
				f.failVerification = true
			case "unknown-controller":
				options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
				options["finalizers"] = []any{value.Map{"skill": "dk-workflows:dk-config"}}
			case "reply-capability":
				f.selectReplyOnly()
				loader := config.Loader{Locations: f.x.f.loc}
				path, err := loader.ScopePath("github.com/o/r")
				if err != nil {
					t.Fatal(err)
				}
				raw := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "integrations": []any{value.Map{"name": "reply-connector", "kind": "capability", "required": true, "skills": []any{"dk-workflows:dk-pr-feedback-reply"}}}}}}
				if err = storage.Write(path, raw); err != nil {
					t.Fatal(err)
				}
			case "producer-contract":
				f.selectDescriptionContract()
				previous := f.x.f.semanticReport
				f.x.f.semanticReport = func(id string, report value.Map) value.Map {
					report = previous(id, report)
					inputs := value.Obj(f.x.f.observed[id]["inputs"])
					if !strings.HasSuffix(id, "/finalizer-verification") && inputs["description_feedback"] != nil {
						value.Obj(report["fields"])["title"] = "Violates the selected title requirement"
					}
					if contract := value.Obj(inputs["producer_contract"]); contract != nil {
						checkedContract = strings.Contains(value.String(value.Obj(contract["invocation"])["instructions"]), descriptionTitleRule) && value.Obj(contract["behavior"])["effective"] == descriptionBehaviorRule
						if checkedContract && value.Obj(value.Obj(inputs["candidate"])["fields"])["title"] != "Return the requested answer" {
							report["verified"] = false
							report["concerns"] = []any{"The candidate violates the selected title requirement."}
						}
					}
					return report
				}
			}
			status, err := f.x.f.run(nil)
			if err != nil || iterationReport(status)["iteration_complete"] == true || f.replies != 0 || f.edits != 0 || f.resolved {
				t.Fatal("failed required verification released selected publication", failure, status["error"], err, f.replies, f.edits)
			}
			if failure == "unknown-controller" && !strings.Contains(value.String(status["error"]), "no verified finalizer completion contract") {
				t.Fatal("unknown selected controller reached ordinary completion", status["error"])
			}
			if failure == "reply-capability" {
				retained, marshalErr := json.Marshal(status)
				if marshalErr != nil || !strings.Contains(string(retained), "reply-connector") {
					t.Fatal("reply-specific setup blocker was bypassed or lost its retained diagnostic", status, marshalErr)
				}
			}
			if failure == "producer-contract" && !checkedContract {
				t.Fatal("independent verifier never checked the actual selected producer contract", status["error"])
			}
		})
	}
}

const descriptionTitleRule = "The title must be exactly 'Return the requested answer'."
const descriptionBehaviorRule = "Preserve unrelated current body sections and independently substantiate the requested change."

func (f *feedbackFixture) selectDescriptionContract() {
	f.comments, f.reviews, f.inline = []any{}, []any{}, []any{}
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["finalizers"] = []any{value.Map{"skill": "dk-workflows:dk-pr-description", "instructions": descriptionTitleRule, "options": value.Map{"update_title": true, "update_body": true}, "behavior": value.Map{"default": value.Map{"override": descriptionBehaviorRule}}}, value.Map{"skill": "dk-workflows:dk-pr-publish"}}
}

func TestFeedbackItemsKeepCompleteLocationsAndStableIdentities(t *testing.T) {
	conversation := value.Map{"threads": []any{}, "inline_comments": []any{value.Map{"id": 1, "body": "Inline", "html_url": "inline", "path": "a.go"}}, "reviews": []any{value.Map{"id": 2, "body": "Review", "html_url": "review"}}, "comments": []any{value.Map{"id": 3, "body": "General", "html_url": "comment"}}}
	items, err := feedbackItems(conversation, nil)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	value.Obj(value.List(conversation["comments"])[0])["body"] = "Changed general feedback"
	after, err := feedbackItems(conversation, nil)
	if err != nil || !value.Equal(items[1:], after[1:]) || items[0]["id"] != after[0]["id"] || value.Equal(items[0], after[0]) {
		t.Fatal("changed one source invalidated unrelated identity/content", items, after, err)
	}
	// GitHub uses separate numeric namespaces for review, review-comment and
	// issue-comment IDs. A completed reply cannot hide another source kind.
	for _, location := range []string{"inline_comments", "reviews", "comments"} {
		value.Obj(value.List(conversation[location])[0])["id"] = 7
	}
	remaining, err := feedbackItems(conversation, map[string]bool{feedbackCommentIdentity("reply-comment", 7): true})
	if err != nil || len(remaining) != 2 || remaining[0]["id"] != "inline_comments:7" || remaining[1]["id"] != "reviews:7" {
		t.Fatal("reply receipt hid another GitHub source namespace", remaining, err)
	}
}

func feedbackJournal(t *testing.T, f *feedbackFixture) []value.Map {
	t.Helper()
	journal, err := publication.New(f.x.f.loc, f.x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := journal.Operations("https://github.com/o/r/pull/9")
	if err != nil {
		t.Fatal(err)
	}
	return operations
}

func newScopedFeedbackFixture(t *testing.T) *feedbackFixture {
	t.Helper()
	f := newFeedbackFixture(t)
	// Scope invalidation is independent of dispatch, exercised by the main and
	// interruption scenarios. Keep all semantic finalizers selected here.
	fixOptions := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	finalizers := value.List(fixOptions["finalizers"])
	fixOptions["finalizers"] = finalizers[:len(finalizers)-1]
	value.Obj(f.x.f.inputs["feedback_bindings"])["reviews:201"] = value.Map{"paths": []any{"go.mod"}}
	previous := f.x.f.semanticReport
	f.x.f.semanticReport = func(id string, report value.Map) value.Map {
		report = previous(id, report)
		inputs := value.Obj(f.x.f.observed[id]["inputs"])
		if item := value.Obj(inputs["feedback_item"]); item["id"] == "reviews:201" && !strings.HasSuffix(id, "/finalizer-verification") {
			report["disposition"], report["answer"], report["findings"] = "answered", "Module identity verified.", []any{}
			report["references"] = []any{"go.mod", item["url"]}
		}
		return report
	}
	return f
}

func TestFeedbackFinalizersScopedCodeAndFeedbackRefresh(t *testing.T) {
	f := newScopedFeedbackFixture(t)
	status, err := f.x.f.run(nil)
	root := f.x.f.id + "/pr-iteration/own_pr/"
	address := root + "0/feedback-item/"
	commentID := address + value.MustDigest("comments:101")
	reviewID := address + value.MustDigest("reviews:201")
	threadID := address + value.MustDigest("thread:TH1")
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.x.f.calls[commentID] != 2 || f.x.f.calls[threadID] != 2 || f.x.f.calls[reviewID] != 1 {
		t.Fatal("code repair did not retain the scoped feedback sibling", status["error"], err, f.x.f.calls)
	}
	seriesInputs := value.Obj(f.x.f.observed[root+"finalizers/0/work"]["inputs"])
	series := value.Obj(seriesInputs["commit_series"])
	if len(value.List(series["commits"])) < 2 || seriesInputs["series_digest"] != value.MustDigest(series) {
		t.Fatal("commit finalizer omitted earlier implementation commits or the current full-series binding", seriesInputs)
	}
	for _, id := range []string{reviewID + "/finalizer-verification", commentID + "/finalizer-verification", threadID + "/finalizer-verification"} {
		if f.x.f.calls[id] != 1 {
			t.Fatal("scoped code repair lost original independent answer verification", id, f.x.f.calls)
		}
	}
}

func TestFeedbackFinalizersChangedFeedbackRefreshKeepsScopedSiblings(t *testing.T) {
	f := newScopedFeedbackFixture(t)
	f.startWithCorrectSource()
	// Same-source siblings isolate feedback invalidation from source invalidation;
	// the code-repair parent retains the unrelated-module sibling separately.
	f.reviews = []any{}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("initial scoped feedback finalizers incomplete", status["error"], err)
	}
	root := f.x.f.id + "/pr-iteration/own_pr/"
	commentID := root + "0/feedback-item/" + value.MustDigest("comments:101")
	threadID := root + "0/feedback-item/" + value.MustDigest("thread:TH1")
	before := value.Obj(value.Clone(f.x.f.calls))
	value.Obj(f.comments[0])["body"] = "General: explain the completed two-valued answer."
	value.Obj(f.comments[0])["updated_at"] = "2026-12-18T01:00:00Z"
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("changed feedback did not refresh its selected outputs", status["error"], err)
	}
	for _, id := range []string{threadID, threadID + "/finalizer-verification", root + "finalizers/0/work", root + "finalizers/0/work/finalizer-verification", root + "finalizers/2/feedback-item/" + value.MustDigest("thread:TH1"), root + "finalizers/2/feedback-item/" + value.MustDigest("thread:TH1") + "/finalizer-verification"} {
		if f.x.f.calls[id] != value.Int(before[id]) {
			t.Fatal("unrelated feedback/commit finalizer was repeated", id, before[id], f.x.f.calls[id])
		}
	}
	for _, id := range []string{commentID, commentID + "/finalizer-verification", root + "finalizers/1/work", root + "finalizers/1/work/finalizer-verification", root + "finalizers/2/feedback-item/" + value.MustDigest("comments:101"), root + "finalizers/2/feedback-item/" + value.MustDigest("comments:101") + "/finalizer-verification"} {
		if f.x.f.calls[id] != value.Int(before[id])+1 {
			t.Fatal("changed feedback did not refresh its original producer and verifier", id, before[id], f.x.f.calls[id])
		}
	}
	if f.x.f.calls[commentID] != value.Int(before[commentID])+1 || f.x.f.calls[root+"finalizers/1/work"] != value.Int(before[root+"finalizers/1/work"])+1 || f.x.f.calls[root+"finalizers/2/feedback-item/"+value.MustDigest("comments:101")] != value.Int(before[root+"finalizers/2/feedback-item/"+value.MustDigest("comments:101")])+1 || f.replies != 0 {
		t.Fatal("changed feedback failed to refresh answer/description or duplicated an identical reply", before, f.x.f.calls, f.replies)
	}
}

func TestFeedbackFinalizersAnswerVerificationBlocksResolution(t *testing.T) {
	t.Run("failed-answer", func(t *testing.T) {
		f := newFeedbackFixture(t)
		f.startWithCorrectSource()
		f.failAnswerVerification = true
		status, err := f.x.f.run(nil)
		if err != nil || iterationReport(status)["iteration_complete"] == true || f.replies != 0 || f.resolved {
			t.Fatal("unverified answer escaped the publication/resolution gate", status["error"], err, f.replies, f.resolved)
		}
	})
	t.Run("omission-and-reply-boundaries", func(t *testing.T) {
		f := newFeedbackFixture(t)
		f.startWithCorrectSource()
		value.Obj(f.comments[0])["body"] = "@other-reviewer, please check the benchmark."
		value.Obj(f.reviews[0])["body"] = "Thanks; no response is needed."
		value.Obj(f.inline[0])["body"] = "@other-reviewer, the benchmark discussion can continue here."
		const extra = "EXTRA_REPLY_ASSIGNMENT_SENTINEL"
		const replacement = "COMPLETE_REPLY_REPLACEMENT_SENTINEL"
		const suppressed = "SUPPRESSED_REPLY_PROMPT_SENTINEL"
		const repoGuidance = "REPOSITORY_WORDING_SENTINEL"
		if err := os.WriteFile(filepath.Join(f.x.f.dir, "AGENTS.md"), []byte(repoGuidance+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "AGENTS.md"}, {"-c", "commit.gpgsign=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "Fixture repository guidance"}, {"push", f.x.remote, "HEAD:refs/heads/main"}} {
			if _, err := tasks.Git(feedbackGitContext(t), f.x.f.dir, args...); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		f.x.f.tip, err = gitstate.Resolve(feedbackGitContext(t), f.x.f.dir, "HEAD", "commit")
		if err != nil {
			t.Fatal(err)
		}
		options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
		options["finalizers"] = value.List(options["finalizers"])[2:]
		reply := value.Obj(value.List(options["finalizers"])[0])
		reply["instructions"] = extra
		reply["options"] = value.Map{"reply_prompt": suppressed}
		reply["behavior"] = value.Map{"default": value.Map{"override": replacement}}
		seen := 0
		f.x.f.nativeCall = func(_ context.Context, id string, native agents.Request) error {
			if !strings.Contains(id, "/finalizers/0/feedback-item/") {
				return nil
			}
			payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
			if err != nil {
				return err
			}
			policy := value.Obj(value.Obj(payload["inputs"])["feedback_policy"])
			setup, err := json.Marshal(payload["repository_setup"])
			if err != nil || payload["skill"] != "dk-workflows:dk-pr-feedback-reply" || policy["additional_instructions"] != extra || policy["reply_instructions"] != replacement || strings.Contains(native.Agent.Instructions, suppressed) || strings.Contains(string(setup), repoGuidance) {
				return fmt.Errorf("selected reply assignment/setup boundary lost: %s %v %s", id, policy, setup)
			}
			seen++
			return nil
		}
		previous := f.x.f.semanticReport
		f.x.f.semanticReport = func(id string, report value.Map) value.Map {
			report = previous(id, report)
			if strings.Contains(id, "/finalizers/0/feedback-item/") && !strings.HasSuffix(id, "/finalizer-verification") {
				report["disposition"], report["answer"] = "no_reply", ""
				report["reason"] = "This peer-to-peer discussion requires no response from the author."
			}
			return report
		}
		status, err := f.x.f.run(nil)
		if err != nil || iterationReport(status)["iteration_complete"] != true || seen != 6 || f.replies != 0 || f.resolutions != 0 || f.resolved {
			t.Fatal("verified omission failed its selected reply contract or published", status["error"], err, seen, f.replies, f.resolutions)
		}
		calls := value.Clone(f.x.f.calls)
		status, err = f.x.f.run(&tasks.Continuation{})
		if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, f.x.f.calls) || f.replies != 0 || f.resolved {
			t.Fatal("private omission did not retain original verified completion", status["error"], err, calls, f.x.f.calls)
		}
	})
}

func TestFeedbackFinalizersResolutionRequiresSeparatePermission(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	fix := value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])
	value.Obj(fix["options"])["permissions"] = value.Map{"resolve_threads": false}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] == true || f.replies != 3 || f.resolved || f.resolutions != 0 || !strings.Contains(value.String(status["error"]), "resolve_threads") {
		t.Fatal("verified replies bypassed separate thread permission", status["error"], err, f.replies, f.resolutions)
	}
}

func newMetadataFeedbackFixture(t *testing.T) *feedbackFixture {
	t.Helper()
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["finalizers"] = value.List(options["finalizers"])[1:]
	f.reviews, f.inline = []any{}, []any{}
	return f
}

func TestFeedbackFinalizersRebindRepliesAfterMetadataChange(t *testing.T) {
	f := newMetadataFeedbackFixture(t)
	changed := false
	previous := f.x.f.semanticReport
	f.x.f.semanticReport = func(id string, report value.Map) value.Map {
		report = previous(id, report)
		if changed && !strings.HasSuffix(id, "/finalizer-verification") && value.Obj(f.x.f.observed[id]["inputs"])["description_feedback"] != nil {
			report["fields"] = value.Map{"title": "Explain the completed answer", "body": "Explain the completed implementation.\n\nFixes #7\n"}
		}
		return report
	}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.edits != 1 || f.resolutions != 0 {
		t.Fatal("initial verified reply publication missing", status["error"], err, f.replies, f.edits, f.resolutions)
	}
	calls := value.Obj(value.Clone(f.x.f.calls))
	changed = true
	value.Obj(f.comments[0])["body"] = "General: explain why the completed answer is correct."
	value.Obj(f.comments[0])["updated_at"] = "2026-12-18T02:00:00Z"
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.edits != 2 || f.resolutions != 0 || f.x.created["title"] != "Explain the completed answer" {
		t.Fatal("current metadata stranded refreshed reply or duplicated effects", status["error"], err, f.replies, f.edits, f.resolutions)
	}
	root := f.x.f.id + "/pr-iteration/own_pr/finalizers/"
	for _, task := range []string{"0/work", "1/feedback-item/" + value.MustDigest("comments:101")} {
		for _, verification := range []string{"", "/finalizer-verification"} {
			id := root + task + verification
			if f.x.f.calls[id] != value.Int(calls[id])+1 {
				t.Fatal("changed original feedback did not refresh selected metadata/reply author and verifier", id, calls[id], f.x.f.calls[id])
			}
		}
	}
}

func TestFeedbackFinalizersMetadataRefreshKeepsUnchangedReply(t *testing.T) {
	f := newMetadataFeedbackFixture(t)
	const section = "\n\nMaintainer context: preserve this current external detail.\n"
	previous := f.x.f.semanticReport
	f.x.f.semanticReport = func(id string, report value.Map) value.Map {
		report = previous(id, report)
		inputs := value.Obj(f.x.f.observed[id]["inputs"])
		if !strings.HasSuffix(id, "/finalizer-verification") && inputs["description_feedback"] != nil && strings.Contains(value.String(value.Obj(inputs["description_current"])["body"]), section) {
			value.Obj(report["fields"])["body"] = "Explain the completed implementation.\n\nFixes #7\n" + section
		}
		return report
	}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.edits != 1 || f.resolutions != 0 {
		t.Fatal("initial unchanged-source metadata/reply publication missing", status["error"], err, f.replies, f.edits, f.resolutions)
	}
	calls := value.Obj(value.Clone(f.x.f.calls))
	f.x.created["body"] = value.String(f.x.created["body"]) + section
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.edits != 2 || f.resolutions != 0 || !strings.Contains(value.String(f.x.created["body"]), section) {
		t.Fatal("metadata refresh stranded unchanged reply or duplicated effects", status["error"], err, f.replies, f.edits, f.resolutions, f.x.created)
	}
	root := f.x.f.id + "/pr-iteration/own_pr/finalizers/"
	for _, verification := range []string{"", "/finalizer-verification"} {
		reply := root + "1/feedback-item/" + value.MustDigest("comments:101") + verification
		if f.x.f.calls[reply] != value.Int(calls[reply]) {
			t.Fatal("metadata refresh reran an unchanged semantic reply sibling", reply, calls[reply], f.x.f.calls[reply])
		}
		description := root + "0/work" + verification
		if f.x.f.calls[description] != value.Int(calls[description])+1 {
			t.Fatal("changed current metadata did not refresh description author and verifier", description, calls[description], f.x.f.calls[description])
		}
	}
}

func TestFeedbackFinalizersRebindRepliesAfterUnrelatedCommit(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	finalizers := value.List(options["finalizers"])
	options["finalizers"] = []any{finalizers[0], finalizers[2], finalizers[3]}
	f.comments, f.reviews = []any{}, []any{}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 1 || f.resolutions != 1 {
		t.Fatal("initial verified replies missing", status["error"], err, f.replies)
	}
	calls := value.Obj(value.Clone(f.x.f.calls))
	external := filepath.Join(t.TempDir(), "external")
	branch := "dk-workflows/" + f.x.f.id
	if _, err := tasks.Git(feedbackGitContext(t), "", "clone", "--quiet", "--branch", branch, f.x.remote, external); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "unrelated.txt"), []byte("Compatible external contribution.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "unrelated.txt"}, {"-c", "commit.gpgsign=false", "-c", "user.name=External", "-c", "user.email=external@example.test", "commit", "-m", "Add unrelated contribution"}, {"push", "origin", "HEAD:refs/heads/" + branch}} {
		if _, err := tasks.Git(feedbackGitContext(t), external, args...); err != nil {
			t.Fatal(err)
		}
	}
	wanted, err := gitstate.Resolve(feedbackGitContext(t), external, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	head, readErr := gitstate.Resolve(feedbackGitContext(t), f.x.f.last.Directory, "HEAD", "commit")
	if err != nil || readErr != nil || iterationReport(status)["iteration_complete"] != true || head != wanted || f.replies != 1 || f.edits != 0 || f.resolutions != 1 {
		t.Fatal("compatible current head stranded completed replies or replayed effects", status["error"], err, readErr, head, wanted, f.replies, f.edits, f.resolutions)
	}
	root := f.x.f.id + "/pr-iteration/own_pr/finalizers/"
	for _, source := range []string{"thread:TH1"} {
		for _, verification := range []string{"", "/finalizer-verification"} {
			id := root + "1/feedback-item/" + value.MustDigest(source) + verification
			if f.x.f.calls[id] != value.Int(calls[id]) {
				t.Fatal("unrelated commit reset a valid source-scoped reply", id, calls[id], f.x.f.calls[id])
			}
		}
	}
	if f.x.f.calls[root+"0/work"] != value.Int(calls[root+"0/work"])+1 || f.x.f.calls[root+"0/work/finalizer-verification"] != value.Int(calls[root+"0/work/finalizer-verification"])+1 {
		t.Fatal("full-series commit assessment missed the compatible inherited commit", calls, f.x.f.calls)
	}
}

func TestFeedbackFinalizersDecisionOnlyRefreshKeepsScopedSibling(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	f.inline = []any{}
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["finalizers"] = []any{value.Map{"skill": "dk-workflows:dk-pr-feedback-reply"}}
	value.Obj(f.x.f.inputs["feedback_bindings"])["reviews:201"] = value.Map{"paths": []any{"go.mod"}}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("initial scoped reply finalizers incomplete", status["error"], err)
	}
	calls := value.Obj(value.Clone(f.x.f.calls))
	s, err := f.x.f.last.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	ctx := feedbackGitContext(t)
	if _, err = s.Capture(ctx, decisions.Source{ID: "reply-rationale", Kind: "user", Author: "user:1", CheckedAt: "2026-12-18T00:00:00Z"}, []byte("Explain the accepted two-valued answer")); err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "reply-rationale", Revision: 1, Constraint: "Explain the accepted two-valued answer", Rationale: "Reviewers require the accepted rationale", UnsafeSimplification: "Reuse an earlier rationale", Consequence: "The answer misstates the settled decision", Scope: decisions.Scope{Statement: "Answer implementation", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: "first.go"}}}}}, Status: "provisional", Sources: []string{"reply-rationale"}, DiscoveredAt: "2026-12-18T00:00:00Z", OverlayPR: f.x.f.last.PR}
	if _, err = s.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(ctx, "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil }); err != nil {
		t.Fatal(err)
	}
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.replies != 0 {
		t.Fatal("decision-only refresh failed or published unselected effects", status["error"], err, f.replies)
	}
	root := f.x.f.id + "/pr-iteration/own_pr/finalizers/0/feedback-item/"
	for _, suffix := range []string{"", "/finalizer-verification"} {
		affected := root + value.MustDigest("comments:101") + suffix
		unaffected := root + value.MustDigest("reviews:201") + suffix
		if f.x.f.calls[affected] != value.Int(calls[affected])+1 || f.x.f.calls[unaffected] != value.Int(calls[unaffected]) {
			t.Fatal("decision change failed selective author/verifier refresh", suffix, calls, f.x.f.calls)
		}
		selected := value.Obj(value.Obj(f.x.f.observed[affected]["inputs"])["repository_decisions"])
		if len(value.List(selected["commitments"])) != 1 {
			t.Fatal("refreshed feedback native assignment omitted applicable decision", affected, selected)
		}
	}
}

func TestFeedbackFinalizersPreserveExternalDescriptionSections(t *testing.T) {
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	f.selectDescriptionContract()
	f.x.f.beforeDevelop = func(r *Runtime) {
		finalize := r.Engine.Finalize
		r.Engine.Finalize = func(ctx context.Context, request Request) (Outcome, error) {
			if request.Invocation.Skill == "dk-workflows:dk-pr-description" {
				selected := []string{}
				request.Binding = &StageBinding{Inputs: &selected}
			}
			return finalize(ctx, request)
		}
	}
	verifiedContracts := 0
	f.x.f.nativeCall = func(_ context.Context, id string, native agents.Request) error {
		if !strings.Contains(id, "/finalizers/0/work/finalizer-verification") {
			return nil
		}
		payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
		if err != nil {
			return err
		}
		contract := value.Obj(value.Obj(payload["inputs"])["producer_contract"])
		invocation, options, behavior := value.Obj(contract["invocation"]), value.Obj(contract["options"]), value.Obj(contract["behavior"])
		if payload["role"] != "finalizer-verifier" || payload["skill"] != "" || !strings.Contains(native.Agent.Instructions, "Independently check the candidate against producer_contract") || invocation["skill"] != "dk-workflows:dk-pr-description" || !strings.Contains(value.String(invocation["instructions"]), descriptionTitleRule) || options["update_title"] != true || options["update_body"] != true || behavior["effective"] != descriptionBehaviorRule || behavior["fingerprint"] != value.Hash([]byte(descriptionBehaviorRule)) {
			return fmt.Errorf("independent native verifier lost selected producer semantics: %v", contract)
		}
		verifiedContracts++
		return nil
	}
	const section = "\n\n## Maintainer notes\nPreserve this unrelated external section.\n"
	previous := f.x.f.semanticReport
	f.x.f.semanticReport = func(id string, report value.Map) value.Map {
		report = previous(id, report)
		inputs := value.Obj(f.x.f.observed[id]["inputs"])
		if !strings.HasSuffix(id, "/finalizer-verification") && inputs["description_feedback"] != nil {
			current := value.Obj(inputs["description_current"])
			if strings.Contains(value.String(current["body"]), section) {
				value.Obj(report["fields"])["body"] = "Updated behavior and validation.\n\nFixes #7\n" + section
			}
		}
		return report
	}
	status, err := f.x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || f.edits != 1 {
		t.Fatal("initial current-description publication failed", status["error"], err, f.edits)
	}
	calls := value.Obj(value.Clone(f.x.f.calls))
	f.x.created["body"] = value.String(f.x.created["body"]) + section
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !strings.Contains(value.String(f.x.created["body"]), section) || f.edits != 2 {
		t.Fatal("metadata-only refresh erased unrelated current body content", status["error"], err, f.x.created, f.edits)
	}
	producer := f.x.f.id + "/pr-iteration/own_pr/finalizers/0/work"
	for _, suffix := range []string{"", "/finalizer-verification"} {
		id := producer + suffix
		if f.x.f.calls[id] != value.Int(calls[id])+1 || !strings.Contains(value.String(value.Obj(value.Obj(f.x.f.observed[id]["inputs"])["description_current"])["body"]), section) {
			t.Fatal("description author/verifier did not consume external metadata", id, calls, f.x.f.calls)
		}
	}
	calls = value.Obj(value.Clone(f.x.f.calls))
	status, err = f.x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, f.x.f.calls) || f.edits != 2 {
		t.Fatal("own description effect did not converge on unchanged restart", status["error"], err, calls, f.x.f.calls, f.edits)
	}
	checkHistoricalDescriptionOriginals(t, f)
	if verifiedContracts != 2 {
		t.Fatal("description verification did not retain independent contract checks and unchanged restart", verifiedContracts)
	}
}

func checkHistoricalDescriptionOriginals(t *testing.T, f *feedbackFixture) {
	t.Helper()
	worker := f.x.f.last.Engine.Worker.(*ManagedWorker)
	for _, operation := range feedbackJournal(t, f) {
		approved := value.Obj(value.Obj(operation["request"])["approved"])
		if approved["kind"] != "edit-pr" {
			continue
		}
		ref := value.Obj(value.Obj(approved["feedback_proof"])["producer"])
		key, fingerprint, native := value.String(ref["key"]), value.String(ref["fingerprint"]), value.Obj(ref["native"])
		assignment, report, err := worker.Store.HistoricalAssignment(key, fingerprint, native)
		if err != nil || value.Obj(assignment["request"])["id"] != ref["task"] || !value.Equal(report["fields"], approved["fields"]) {
			t.Fatal("valid exact historical description original rejected", err)
		}
		if _, _, err := worker.Store.HistoricalAssignment(key, strings.Repeat("0", 64), native); err == nil {
			t.Fatal("missing historical capture accepted")
		}
		changed := value.Merge(native, value.Map{"hash": strings.Repeat("0", 64)})
		if _, _, err := worker.Store.HistoricalAssignment(key, fingerprint, changed); err == nil {
			t.Fatal("historical capture accepted a different native receipt")
		}
		capture, err := storage.Read(filepath.Join(worker.Store.Root, "inputs", "capture-"+fingerprint+".json"))
		if err != nil {
			t.Fatal(err)
		}
		hash := value.String(value.Obj(value.Obj(capture["inputs"])["assignment"])["sha256"])
		path := filepath.Join(worker.Store.Root, "inputs", hash+".json")
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte("damaged historical assignment"), 0644); err != nil {
			t.Fatal(err)
		}
		_, _, rejected := worker.Store.HistoricalAssignment(key, fingerprint, native)
		restored := os.WriteFile(path, original, 0644)
		if rejected == nil || restored != nil {
			t.Fatal("damaged historical assignment accepted or restoration failed", rejected, restored)
		}
		if _, _, err = worker.Store.HistoricalAssignment(key, fingerprint, native); err != nil {
			t.Fatal("exact restored historical original rejected", err)
		}
		return
	}
	t.Fatal("historical description assertion never reached an actual journaled effect")
}
