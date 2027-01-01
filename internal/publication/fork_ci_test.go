package publication

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestForkApprovalJournalRecoveryAndGuards(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "late-author", "new-base", "lost-response", "delay", "permission", "changed-head", "advanced-attempt", "deployment", "moved-source", "post-deployment"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			p := github.Pull{Host: "github.com", Repository: "o/r", URL: "https://github.com/o/r/pull/1", Number: 1, AuthorID: 7, Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), BaseTip: strings.Repeat("b", 40), HeadRef: "topic", BaseRef: "main", HeadRepository: "guest/r", State: "open"}
			author := 7
			sends, jobs, attempt := 0, 0, 1
			status, conclusion := "completed", "action_required"
			fork, base := value.Map{"id": 2, "full_name": "guest/r"}, value.Map{"id": 1, "full_name": "o/r"}
			assoc := value.Map{"number": 1, "html_url": p.URL, "head": value.Map{"sha": p.Head, "ref": p.HeadRef, "repo": fork}, "base": value.Map{"sha": p.Base, "ref": p.BaseRef, "repo": base}}
			api := gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				switch {
				case method == "POST" && strings.HasSuffix(path, "/approve"):
					sends++
					if mode != "delay" {
						status, conclusion, jobs = "in_progress", "", 1
					}
					if mode == "lost-response" || mode == "moved-source" {
						return nil, errors.New("lost response")
					}
					return nil, nil
				case path == "repos/o/r/pulls/1":
					head := p.Head
					if mode == "changed-head" {
						head = strings.Repeat("c", 40)
					}
					return value.Map{"number": 1, "html_url": p.URL, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": author}, "head": value.Map{"sha": head, "ref": p.HeadRef, "repo": fork}, "base": value.Map{"sha": p.Base, "ref": p.BaseRef, "repo": base}}, nil
				case strings.Contains(path, "/git/ref/heads/"):
					head := p.Head
					if strings.HasSuffix(path, "/main") {
						head = p.BaseTip
					}
					return value.Map{"object": value.Map{"sha": head}}, nil
				case strings.HasPrefix(path, "repos/o/r/pulls?state=open&head="):
					if sends > 0 {
						return []any{}, nil
					}
					return []any{assoc}, nil
				case path == "repos/o/r/actions/runs/42":
					if mode == "late-author" {
						author = 8
					}
					associations := []any{assoc}
					if mode == "moved-source" {
						associations = []any{}
					}
					return value.Map{"id": 42, "run_attempt": attempt, "head_sha": p.Head, "head_branch": p.HeadRef, "event": "pull_request", "repository": base, "head_repository": fork, "status": status, "conclusion": conclusion, "pull_requests": associations}, nil
				case strings.Contains(path, "/attempts/1/jobs?"):
					list := []any{}
					if jobs > 0 {
						list = append(list, value.Map{"id": 9})
					}
					return value.Map{"total_count": jobs, "jobs": list}, nil
				case strings.HasSuffix(path, "/pending_deployments"):
					if mode == "deployment" || mode == "post-deployment" && sends > 0 {
						return []any{value.Map{"id": 3}}, nil
					}
					return []any{}, nil
				}
				return nil, fmt.Errorf("unexpected %s %s", method, path)
			})
			ready := func(context.Context) error {
				if mode == "permission" {
					return errors.New("denied")
				}
				return nil
			}
			publisher := ForkCI{API: api, Ready: ready, Review: "new-reference"}
			loc := storage.Locations{Home: t.TempDir()}
			j, err := New(loc, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			approved := value.Map{"pull": value.Clone(p), "run_id": 42, "attempt": 1, "repository_id": 1, "head_repository_id": 2}
			op, err := j.Prepare(ctx, "ci-approve", p.URL, value.Map{"review": "original"}, approved)
			if err != nil {
				t.Fatal(err)
			}
			duplicate, err := j.Prepare(ctx, "ci-approve", p.URL, value.Map{"review": "new-reference"}, approved)
			if err != nil || duplicate["operation"] != op["operation"] {
				t.Fatal("changed evidence bypassed run/attempt dedup", duplicate, err)
			}
			if len(value.List(duplicate["preparations"])) != 1 || !value.Equal(value.List(duplicate["preparations"])[0], op["request"]) || op["operation_id"] != duplicate["operation_id"] {
				t.Fatal(duplicate)
			}
			stale := publisher
			stale.Review = "original"
			if _, err = j.Execute(ctx, value.String(op["operation"]), stale, false); err == nil || sends != 0 {
				t.Fatal("stale review dispatched", err)
			}
			if mode == "new-base" {
				publisher.Review = "new-target"
				oldPath := value.String(op["operation"])
				p.BaseTip = strings.Repeat("d", 40)
				approved["pull"] = value.Clone(p)
				op, err = j.Prepare(ctx, "ci-approve", p.URL, value.Map{"review": "new-target"}, approved)
				if err != nil || op["operation"] == oldPath {
					t.Fatal("stale preparation reused", op, err)
				}
				retired, err := j.Load(oldPath)
				if err != nil || retired["status"] != "not_applied" || retired["intent"] != nil {
					t.Fatal(retired, err)
				}
				if _, err = j.Execute(ctx, oldPath, publisher, false); err == nil {
					t.Fatal("retired authorization dispatched")
				}
			}
			path := value.String(op["operation"])
			result, err := j.Execute(ctx, path, publisher, false)
			if mode == "success" || mode == "new-base" || mode == "advanced-attempt" {
				if err != nil || result["status"] != "verified" || value.Obj(result["receipt"])["ci_success"] != nil {
					t.Fatal(result, err)
				}
			} else if err == nil {
				t.Fatal("guard did not block", mode, result)
			}
			want := 1
			if mode == "permission" || mode == "late-author" || mode == "changed-head" || mode == "deployment" {
				want = 0
			}
			if sends != want {
				t.Fatal("unexpected dispatches", sends, want)
			}
			if sends == 0 {
				return
			}
			// Reopen from disk, including a lost response; never send again.
			reopened, err := New(loc, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if mode == "delay" {
				status, conclusion, jobs = "in_progress", "", 1
			}
			if mode == "advanced-attempt" {
				attempt++
			}
			result, err = reopened.Execute(ctx, path, ForkCI{API: api, ReconcileOnly: true}, true)
			if mode == "advanced-attempt" {
				if err == nil {
					t.Fatal("accepted later attempt")
				}
			} else if err != nil || result["status"] != "verified" {
				t.Fatal(result, err)
			}
			if sends != 1 {
				t.Fatal("reconciliation resent approval", sends)
			}
			_, _ = reopened.Execute(ctx, path, publisher, false)
			if sends != 1 {
				t.Fatal("verified operation resent", sends)
			}
			if mode == "new-base" {
				p.BaseTip = strings.Repeat("e", 40)
				approved["pull"] = value.Clone(p)
				next, err := j.Prepare(ctx, "ci-approve", p.URL, value.Map{"review": "later-target"}, approved)
				if err != nil || next["operation"] != path {
					t.Fatal("replaced a sent approval", next, err)
				}
			}
		})
	}
}

func TestForkPreparationHistory(t *testing.T) {
	t.Parallel()
	j := journal(t)
	const target = "https://github.com/o/r/pull/1"
	approved := value.Map{"run_id": 42, "attempt": 1, "repository_id": 1, "head_repository_id": 2, "pull": value.Map{"Head": strings.Repeat("a", 40)}}
	var path string
	for i, review := range []string{"original", "current", "latest", "latest"} {
		op, err := j.Prepare(t.Context(), "ci-approve", target, value.Map{"review": review}, approved)
		if err != nil || len(value.List(op["preparations"])) != min(i, 2) || i > 0 && op["operation"] != path {
			t.Fatal(op, err)
		}
		path = value.String(op["operation"])
	}
	if _, err := j.Prepare(t.Context(), "ci-approve", target, value.Map{"review": "foreign"}, value.Merge(approved, value.Map{"repository_id": 9})); err == nil {
		t.Fatal("rebound the same attempt to a different repository")
	}
	retained, err := j.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(value.Obj(value.List(retained["preparations"])[0])["expected"])["review"] = "changed"
	if err = storage.Write(path, retained); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Load(path); err == nil {
		t.Fatal("accepted changed preparation history")
	}
}
