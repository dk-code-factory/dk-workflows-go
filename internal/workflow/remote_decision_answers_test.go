package workflow

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const remoteAnswerPath = "tests/integration/_schema.py"

type remoteAnswerFixture struct {
	head, target, body, before, after, mode string
	writes                                  int
	postDrift                               bool
	commit                                  value.Map
}

func remoteAnswerBlob(text string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d%c%s", len(text), 0, text))))
}

func (f *remoteAnswerFixture) call(_ context.Context, method, path string, input value.Map) (any, error) {
	if method == "POST" && path == "graphql" {
		request := value.Obj(value.Obj(input["variables"])["input"])
		if request["expectedHeadOid"] != f.head || value.Obj(request["branch"])["repositoryNameWithOwner"] != "o/fork" || value.Obj(request["branch"])["branchName"] != "topic" {
			return nil, errors.New("remote commit lost its exact conditional branch guard")
		}
		additions := value.List(value.Obj(request["fileChanges"])["additions"])
		if len(additions) != 1 || value.Obj(additions[0])["path"] != remoteAnswerPath {
			return nil, errors.New("unexpected remote effect scope")
		}
		bytes, err := base64.StdEncoding.DecodeString(value.String(value.Obj(additions[0])["contents"]))
		if err != nil || string(bytes) != f.after {
			return nil, errors.New("remote mutation changed reviewed replacement bytes")
		}
		message := value.Obj(request["message"])
		id := strings.Repeat("c", 40)
		f.commit = value.Map{"sha": id, "parents": []any{value.Map{"sha": f.head}}, "author": value.Map{"id": 7}, "commit": value.Map{"message": value.String(message["headline"]) + "\n\n" + value.String(message["body"])}, "files": []any{value.Map{"filename": remoteAnswerPath, "sha": remoteAnswerBlob(f.after), "status": "modified"}}}
		f.writes++
		f.head = id
		if f.postDrift {
			f.target = strings.Repeat("d", 40)
		}
		return value.Map{"data": value.Map{"createCommitOnBranch": value.Map{"commit": value.Map{"oid": id}}}}, nil
	}
	if method != "GET" {
		return nil, errors.New("unexpected remote mutation")
	}
	switch {
	case path == "repos/o/r/pulls/1":
		return value.Map{"number": 1, "html_url": "https://github.com/o/r/pull/1", "state": "open", "merged": false, "draft": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": f.head, "ref": "topic", "repo": value.Map{"full_name": "o/fork"}}, "base": value.Map{"sha": strings.Repeat("b", 40), "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
	case path == "repos/o/fork/git/ref/heads/topic":
		return value.Map{"object": value.Map{"sha": f.head}}, nil
	case path == "repos/o/r/git/ref/heads/main":
		return value.Map{"object": value.Map{"sha": f.target}}, nil
	case path == "repos/o/r/pulls/comments/4902140698":
		return value.Map{"id": 4902140698, "html_url": "https://github.com/o/r/pull/1#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/o/r/pulls/1", "user": value.Map{"login": "github-code-quality[bot]"}, "body": f.body, "updated_at": "2026-12-13T03:52:06Z", "path": remoteAnswerPath, "commit_id": f.head, "side": "RIGHT", "line": 1 + f.writes}, nil
	case path == "user":
		return value.Map{"id": 7, "login": "user7"}, nil
	case strings.HasPrefix(path, "repos/o/fork/git/trees/"):
		id := strings.TrimPrefix(path, "repos/o/fork/git/trees/")
		entries := map[string]value.Map{
			strings.Repeat("a", 40): {"path": "tests", "type": "tree", "mode": "040000", "sha": strings.Repeat("1", 40)},
			strings.Repeat("1", 40): {"path": "integration", "type": "tree", "mode": "040000", "sha": strings.Repeat("2", 40)},
			strings.Repeat("2", 40): {"path": "_schema.py", "type": "blob", "mode": f.mode, "sha": remoteAnswerBlob(f.before)},
			strings.Repeat("c", 40): {"path": "tests", "type": "tree", "mode": "040000", "sha": strings.Repeat("3", 40)},
			strings.Repeat("3", 40): {"path": "integration", "type": "tree", "mode": "040000", "sha": strings.Repeat("4", 40)},
			strings.Repeat("4", 40): {"path": "_schema.py", "type": "blob", "mode": f.mode, "sha": remoteAnswerBlob(f.after)},
		}
		if entry := entries[id]; entry != nil {
			return value.Map{"truncated": false, "tree": []any{entry}}, nil
		}
	case strings.HasPrefix(path, "repos/o/fork/git/blobs/"):
		for _, content := range []string{f.before, f.after} {
			if strings.HasSuffix(path, remoteAnswerBlob(content)) {
				return value.Map{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}, nil
			}
		}
	case path == "repos/o/fork/commits/"+strings.Repeat("c", 40)+"?per_page=100":
		return f.commit, nil
	case strings.Contains(path, "/check-runs?"):
		return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": f.head, "name": "remote regression", "status": "completed", "conclusion": "success"}}}, nil
	case strings.Contains(path, "/status?"):
		return value.Map{"total_count": 0, "statuses": []any{}}, nil
	}
	return nil, fmt.Errorf("unexpected remote request %s", path)
}

func TestDecisionAnswersPermitActualRemoteSuggestionCommitWithUnchangedCheckout(t *testing.T) {
	t.Parallel()
	for _, movement := range []string{"none", "head", "source", "blob", "mode", "local", "replacement", "post-effect-target", "integration"} {
		t.Run(movement, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, suggestionPolicyKey{}, suggestionPolicy{Owner: "dk-workflows:dk-pr-fix", Options: value.Map{"permissions": value.Map{"push_commits": true}}})
			r := suggestionRuntime(t)
			fixture := &remoteAnswerFixture{head: strings.Repeat("a", 40), target: strings.Repeat("b", 40), body: "Return a consistent tuple.", before: "return old\n", after: "return new\n", mode: "100644"}
			r.API = decisionAPI(fixture.call)
			local := filepath.Join(r.Directory, filepath.FromSlash(remoteAnswerPath))
			if err := os.MkdirAll(filepath.Dir(local), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(local, []byte(fixture.before), 0644); err != nil {
				t.Fatal(err)
			}
			profile := policyFixture(t, r.Locations, r.Repository, remoteAnswerPath, false)
			id := tasks.ID()
			r.Engine.Lifecycle = repairControl(t, r.Locations, id, profile)
			if err := r.Engine.Lifecycle.Admit(ctx, "remote-answer-fixture"); err != nil {
				t.Fatal(err)
			}
			snapshot, err := (publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: r.API}}).InspectSuggestion(ctx, r.PR, 4902140698)
			if err != nil {
				t.Fatal(err)
			}
			request := Request{ID: id, DecisionPolicies: profile, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}, Inputs: value.Map{"action": "suggestion-prepare", "head": fixture.head, "comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "Reviewed exact remote replacement", "message": "Fix tuple", "validation": "ci", "changes": []any{value.Map{"path": remoteAnswerPath, "before": fixture.before, "after": fixture.after}}}}
			if out, err := r.addressFeedback(ctx, request); err == nil || out.Complete || fixture.writes != 0 {
				t.Fatal("silence authorized remote commit", out, err)
			}
			state, err := policies.Read(ctx, r.Engine.Lifecycle)
			if err != nil || len(state.Questions) != 2 {
				t.Fatal("commit/push did not retain two exact boundary questions", state, err)
			}
			for _, q := range state.Questions {
				if q.Scope.ObservedSources == nil || q.Scope.ObservedSources.Entries[0].Hash != value.Hash([]byte(fixture.before)) || q.Scope.Effects[0].Before == value.Hash([]byte(fixture.before)) {
					t.Fatal("remote Git-blob identity was confused with observed local bytes", q)
				}
				if err = policies.AnswerQuestion(ctx, r.Engine.Lifecycle, r.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I permit this exact remote proposal", Interpretation: "permit this exact remote proposal", Permit: true}); err != nil {
					t.Fatal("exact remote proposal permit rejected unchanged local source", err)
				}
			}
			prepared, err := r.addressFeedback(ctx, request)
			if err != nil || !prepared.Complete {
				t.Fatal("permitted remote preparation failed", prepared, err)
			}
			operation := value.String(value.Obj(prepared.Report["suggestion"])["operation"])
			request.Inputs = value.Map{"action": "suggestion-commit", "operation": operation}
			switch movement {
			case "head":
				fixture.head = strings.Repeat("d", 40)
			case "source":
				fixture.body = "Changed review concern"
			case "blob":
				fixture.before = "foreign source\n"
			case "mode":
				fixture.mode = "100755"
			case "local":
				if err = os.WriteFile(local, []byte("foreign local source\n"), 0644); err != nil {
					t.Fatal(err)
				}
			case "replacement":
				request.Inputs = value.Map{"action": "suggestion-prepare", "head": fixture.head, "comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "Reviewed exact remote replacement", "message": "Fix tuple", "validation": "ci", "changes": []any{value.Map{"path": remoteAnswerPath, "before": fixture.before, "after": "different replacement\n"}}}
			case "integration":
				ctx = integrationContext(ctx, []integrationUse{{Role: "reviewer"}})
			case "post-effect-target":
				fixture.postDrift = true
			}
			out, err := r.addressFeedback(ctx, request)
			if movement == "none" {
				if err != nil || !out.Complete || fixture.writes != 1 {
					t.Fatal("exact sourced answers did not release actual remote commit/CI", out, err, fixture.writes)
				}
				request.Inputs["action"] = "suggestion-reconcile"
				if out, err = r.addressFeedback(ctx, request); err != nil || !out.Complete || fixture.writes != 1 {
					t.Fatal("read-only reconciliation replayed mutation or lost permits", out, err, fixture.writes)
				}
			} else if err == nil || out.Complete || fixture.writes != map[bool]int{true: 1, false: 0}[movement == "post-effect-target"] {
				t.Fatal("changed current evidence escaped publication checks", movement, out, err, fixture.writes)
			}
			if movement == "post-effect-target" {
				journal, openErr := publication.New(r.Locations, r.Directory)
				if openErr != nil {
					t.Fatal(openErr)
				}
				retained, loadErr := journal.Load(operation)
				if loadErr != nil || value.Obj(retained["receipt"])["commit"] != strings.Repeat("c", 40) {
					t.Fatal("post-effect drift lost applied receipt", retained, loadErr)
				}
			}
			bytes, _ := os.ReadFile(local)
			if movement != "local" && string(bytes) != "return old\n" {
				t.Fatal("remote commit modified the local checkout", string(bytes))
			}
		})
	}
}
