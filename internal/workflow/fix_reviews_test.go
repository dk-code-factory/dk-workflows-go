package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFeedbackFinalizersRecoverReviewRequest(t *testing.T) {
	if runParallelComponentProcess(t) {
		return
	}
	f := newFeedbackFixture(t)
	f.startWithCorrectSource()
	f.selectReplyOnly()
	f.comments, f.inline, f.reviews = []any{}, []any{}, []any{}
	options := value.Obj(value.Obj(value.Obj(f.x.f.iterationOptions["routes"])["own_pr"])["options"])
	options["permissions"] = value.Map{"request_review": true}
	options["finalizers"] = []any{value.Map{"skill": publishSkill, "options": value.Map{"review_requests": value.Map{"reviewers": []any{"alice"}, "team_reviewers": []any{}}}}}
	base := f.x.f.apiOverride
	sends := 0
	events := []any{}
	f.x.f.apiOverride = func() github.API {
		api := base()
		return issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			const pr = "https://github.com/o/r/pull/9"
			switch method + " " + path {
			case "GET repos/o/r":
				raw, err := api.Call(ctx, method, path, body)
				if err != nil {
					return nil, err
				}
				return value.Merge(value.Obj(raw), value.Map{"permissions": value.Map{"pull": true, "push": true}}), nil
			case "GET repos/o/r/collaborators/alice/permission":
				return value.Map{"permission": "read", "user": value.Map{"login": "alice", "id": 8}}, nil
			case "GET repos/o/r/pulls/9/requested_reviewers?per_page=100&page=1":
				return value.Map{"users": []any{}, "teams": []any{}}, nil
			case "POST graphql":
				if strings.Contains(value.String(body["query"]), "REVIEW_REQUESTED_EVENT") {
					timeline := value.Map{"nodes": events, "pageInfo": value.Map{"hasNextPage": false}}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "timelineItems": timeline}}}}, nil
				}
			case "POST repos/o/r/pulls/9/requested_reviewers":
				sends++
				if !value.Equal(body["reviewers"], []any{"alice"}) {
					t.Error(body)
				}
				events = append(events, value.Map{"id": "R1", "createdAt": time.Now().UTC().Format(time.RFC3339Nano), "pullRequest": value.Map{"url": pr}, "actor": value.Map{"databaseId": 7}, "requestedReviewer": value.Map{"__typename": "User", "databaseId": 8}})
				return nil, errors.New("lost review response")
			}
			return api.Call(ctx, method, path, body)
		})
	}
	status, err := f.x.f.run(nil)
	if err != nil || sends != 1 || iterationReport(status)["iteration_complete"] == true {
		t.Fatal(status["error"], err, sends, iterationReport(status)["error"])
	}
	status, err = f.x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || sends != 1 || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status["error"], err, sends, iterationReport(status)["error"])
	}
	for _, op := range feedbackJournal(t, f) {
		a := value.Obj(value.Obj(op["request"])["approved"])
		if a["kind"] == "request-review" && op["status"] == "verified" && value.Obj(a["fix_review"])["source"] == "override" {
			return
		}
	}
	t.Fatal("missing verified review request")
}

func TestFixReviewAuthority(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	e := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
	r := Runtime{Engine: e, Repository: e.Repository, Locations: loc, PR: "https://github.com/o/r/pull/9"}
	r.Bind()
	e.BeforeLeaf, e.AfterLeaf = nil, nil
	head := strings.Repeat("a", 40)
	empty := value.Map{"reviewers": []any{}, "team_reviewers": []any{}}
	opts := value.Map{"review_requests": empty}
	owner := value.Map{"finalizers": []any{value.Map{"skill": publishSkill, "options": opts}}, "permissions": value.Map{"request_review": true}}
	ctx := context.WithValue(t.Context(), suggestionPolicyKey{}, suggestionPolicy{Owner: fixOwner, Options: owner})
	req := Request{ID: "publisher", selectedFinalizer: true, Invocation: config.Invocation{Skill: publishSkill, Options: opts}, development: &developmentAuthority{}}
	original := value.Map{}
	req.development.Original.Inputs = original
	if ok, err := r.fixReviewEnabled(ctx, req); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got, err := r.fixRecipients(ctx, req, head)
	if err != nil || got["source"] != "override" || !value.Equal(got["reviewers"], []any{}) {
		t.Fatal(err, got)
	}
	a := fixReviewPayload(github.Pull{URL: r.PR, Head: head}, got)
	if err := r.verifyFixRecipients(ctx, req, a); err != nil {
		t.Fatal(err)
	}
	opts["review_requests"] = value.Map{"reviewers": []any{"other"}, "team_reviewers": []any{}}
	if r.verifyFixRecipients(ctx, req, a) == nil {
		t.Fatal("override drift accepted")
	}
	original["review_recipients"] = empty
	got, err = r.fixRecipients(ctx, req, head)
	if err != nil || got["source"] != "explicit" || !value.Equal(got["reviewers"], []any{}) {
		t.Fatal(err, got)
	}
	original["review_recipients"] = value.Map{"reviewers": []any{"alice"}}
	if _, err := r.fixRecipients(ctx, req, head); err == nil {
		t.Fatal("incomplete explicit lists accepted")
	}
	original["allow_review_requests"] = false
	if ok, err := r.fixReviewEnabled(ctx, req); ok || err != nil {
		t.Fatal(ok, err)
	}
	original["allow_review_requests"] = true
	value.Obj(owner["permissions"])["request_review"] = false
	if ok, err := r.fixReviewEnabled(ctx, req); ok || err != nil {
		t.Fatal(ok, err)
	}
	owner["finalizers"] = []any{}
	if _, err := r.fixReviewEnabled(ctx, req); err == nil {
		t.Fatal("omitted publisher accepted")
	}
}
