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

func TestApproverOverride(t *testing.T) {
	t.Parallel()
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}, PR: "https://github.com/o/r/pull/2", Repository: "github.com/o/r"}
	head := strings.Repeat("a", 40)
	for _, users := range [][]any{{}, {"Alice", "Bob"}} {
		opts := value.Map{"review_requests": value.Map{"reviewers": users, "team_reviewers": []any{}}}
		report, err := r.Approvers(t.Context(), head, opts)
		if err != nil || report["source"] != "override" || !value.Equal(report["selection"], opts["review_requests"]) || report["complete"] != true {
			t.Fatal(report, err)
		}
		if err := r.verifySelection(t.Context(), report, opts); err != nil {
			t.Fatal(err)
		}
		report["team_reviewers"] = []any{"new"}
		if err := r.verifySelection(t.Context(), report, opts); err == nil {
			t.Fatal("changed recipients accepted")
		}
		if _, err := r.Approvers(t.Context(), head[:7], opts); err == nil {
			t.Fatal("short head accepted")
		}
	}
}

func TestApproverDiscovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	if err := os.Mkdir(filepath.Join(dir, ".github"), 0755); err != nil {
		t.Fatal(err)
	}
	for file, contents := range map[string]string{"CODEOWNERS": "* @alice", ".github/CODEOWNERS": "* @alice\n/src/ @o/core @outsider\n/src/other.go\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "-qm", "ownership")
	base := git("rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(dir, ".github", "CODEOWNERS")); err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/o/r/pull/2"
	head := strings.Repeat("a", 40)
	user := func(id int, name string) value.Map { return value.Map{"id": id, "login": name, "type": "User"} }
	alice, bob, author := user(2, "Alice"), user(3, "Bob"), user(1, "author")
	bot := user(4, "robot")
	bot["type"] = "Bot"
	team := value.Map{"slug": "Core", "id": 7}
	reviews := []any{value.Map{"state": "APPROVED", "user": author}, value.Map{"state": "COMMENTED", "user": bot}, value.Map{"state": "DISMISSED", "user": bob}, value.Map{"state": "APPROVED", "user": nil}, value.Map{"id": 8, "state": "CHANGES_REQUESTED", "user": alice}}
	pending := []any{team}
	path := "src/file.go"
	denied, drift := false, false
	api := decisionAPI(func(_ context.Context, m, endpoint string, _ value.Map) (any, error) {
		if m != "GET" {
			t.Fatal(m)
		}
		switch endpoint {
		case "repos/o/r/pulls/2":
			repo := value.Map{"full_name": "o/r"}
			return value.Map{"html_url": pr, "number": 2, "state": "open", "draft": false, "merged": false, "user": author, "base": value.Map{"sha": base, "ref": "main", "repo": repo}, "head": value.Map{"sha": head, "ref": "feature", "repo": repo}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "repos/o/r/pulls/2/requested_reviewers?per_page=100&page=1":
			return value.Map{"users": []any{}, "teams": pending}, nil
		case "repos/o/r/pulls/2/reviews?per_page=100&page=1":
			return reviews, nil
		case "repos/o/r/collaborators?affiliation=all&per_page=100&page=1":
			if denied {
				return nil, errors.New("permission denied")
			}
			return []any{alice, bob, author, bot}, nil
		case "repos/o/r/teams?per_page=100&page=1":
			if drift {
				head = strings.Repeat("c", 40)
			}
			return []any{team}, nil
		case "repos/o/r/pulls/2/files?per_page=100&page=1":
			return []any{value.Map{"filename": path}}, nil
		case "repos/o/r/commits?sha=" + base + "&path=src%2Fother.go&per_page=10":
			return []any{value.Map{"author": author}, value.Map{"author": bob}}, nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", endpoint)
	})
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}, PR: pr, Repository: "github.com/o/r", Directory: dir, API: api}
	check := func(users, teams []any) value.Map {
		report, err := r.Approvers(ctx, head, nil)
		if err != nil || report["complete"] != true || !value.Equal(report["reviewers"], users) || !value.Equal(report["team_reviewers"], teams) {
			t.Fatal(err, report)
		}
		return report
	}
	first := check([]any{"alice"}, []any{"core"})
	pending, reviews = []any{}, reviews[:4]
	if err := r.verifySelection(ctx, first, nil); err == nil {
		t.Fatal("stale evidence")
	}
	check([]any{}, []any{"core"})
	path = "src/other.go"
	check([]any{"bob"}, []any{})
	for i := range 2 {
		denied, drift = i == 0, i == 1
		if report, err := r.Approvers(ctx, head, nil); err == nil || report["complete"] != false || len(value.List(report["blockers"])) == 0 {
			t.Fatal(report, err)
		}
	}
}

func TestApproverHandoff(t *testing.T) {
	t.Parallel()
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	r := Runtime{Engine: &Engine{Config: l, Upstream: "github.com/o/upstream"}, PR: "https://GitHub.com/O/R/pull/002/", Repository: "github.com/o/r"}
	head := strings.Repeat("a", 40)
	path, err := l.ScopePath(r.Engine.Upstream)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-approvers": value.Map{"behavior": value.Map{"default": value.Map{"override": "Custom reviewer selection"}}}}}); err != nil {
		t.Fatal(err)
	}
	result, err := r.ApproverHandoff(head, nil)
	if err != nil || result["pr"] != "https://github.com/o/r/pull/2" || result["source"] != "automatic" || result["action"] != "discover" || result["selection"] != nil || result["selection_digest"] != nil || value.Obj(result["behavior"])["effective"] != "Custom reviewer selection" {
		t.Fatal(result, err)
	}
	selection := value.Map{"reviewers": []any{}, "team_reviewers": []any{}}
	result, err = r.ApproverHandoff(head, value.Map{"review_requests": selection})
	if err != nil || result["action"] != "return" || result["source"] != "override" || result["provenance"] != "invocation" || !value.Equal(result["selection"], selection) {
		t.Fatal(result, err)
	}
	if _, err := r.ApproverHandoff(head[:7], nil); err == nil {
		t.Fatal("short head")
	}
	for _, url := range []string{"http://github.com/o/r/pull/2", "https://user@github.com/o/r/pull/2", "https://github.com/o/x/pull/2", "https://github.com/o/r/pull/0", "https://github.com/o/r/pull/2?x"} {
		r.PR = url
		if _, err := r.ApproverHandoff(head, nil); err == nil {
			t.Fatal(url)
		}
	}
}

func TestManagedApprovers(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "disabled", "custom", "empty", "missing", "duplicate", "ineligible", "receipt", "drift", "assignment", "wrong-pr", "bad-options"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			loc := storage.Locations{Home: t.TempDir()}
			e := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
			head := strings.Repeat("a", 40)
			pull := handlerPull(head)
			user := value.Map{"login": "Alice", "type": "User", "id": 2}
			reads, calls := 0, 0
			r := Runtime{Engine: e, Locations: loc, Repository: e.Repository, PR: value.String(pull["html_url"]), Directory: t.TempDir(), API: decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				reads++
				switch method + " " + path {
				case "GET repos/o/r/pulls/1":
					return value.Clone(pull), nil
				case "GET repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case "GET repos/o/r/pulls/1/requested_reviewers?per_page=100&page=1":
					return value.Map{"users": []any{user}, "teams": []any{}}, nil
				case "GET repos/o/r/pulls/1/reviews?per_page=100&page=1", "GET repos/o/r/teams?per_page=100&page=1":
					return []any{}, nil
				case "GET repos/o/r/collaborators?affiliation=all&per_page=100&page=1":
					return []any{user}, nil
				}
				t.Fatal(method, path)
				return nil, nil
			})}
			req := Request{ID: "approvers", Invocation: config.Invocation{Skill: approverSkill}, Inputs: value.Map{"head": head}}
			if mode != "default" && mode != "assignment" {
				req.Invocation.Behavior = value.Map{"default": value.Map{"override": "Only prior reviewers."}}
			}
			switch mode {
			case "disabled":
				req.Inputs["publisher_options"] = value.Map{"review_requests": value.Map{"reviewers": []any{}, "team_reviewers": []any{}}}
			case "assignment":
				req.Invocation.Instructions = "Only prior reviewers."
			case "wrong-pr":
				req.Inputs["pr"] = "https://github.com/o/r/pull/2"
			case "bad-options":
				req.Inputs["publisher_options"] = "ignored"
			}
			e.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				calls++
				if child.Role != "reviewer" || !strings.Contains(child.Invocation.Instructions, "Only prior reviewers.") {
					t.Fatal(child.Role, child.Invocation.Instructions)
				}
				report := value.Map{"complete": true, "evidence": []any{r.PR}, "findings": []any{}, "reviewers": []any{"alice"}, "team_reviewers": []any{}, "reasons": value.Map{"alice": "prior request"}}
				switch mode {
				case "empty", "missing":
					report["reviewers"] = []any{}
					report["reasons"] = value.Map{"none": "no prior review"}
					if mode == "missing" {
						delete(report, "reasons")
					}
				case "duplicate":
					report["reviewers"] = []any{"alice", "alice"}
				case "ineligible":
					report["reviewers"] = []any{"bob"}
					report["reasons"] = value.Map{"bob": "suggestion"}
				case "drift":
					user["id"] = 3
				}
				data, err := value.Canonical(report)
				if err != nil {
					t.Fatal(err)
				}
				id := tasks.ID()
				native := value.Map{"taskId": id, "text": string(data), "cost": value.Map{"status": "completed"}}
				if err := tasks.SaveNativeReceipt(ctx, loc, child.ID, native); err != nil {
					t.Fatal(err)
				}
				ref, err := tasks.NativeReceiptReference(ctx, loc, child.ID, id, data, native)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "receipt" {
					report["reasons"] = value.Map{"alice": "changed"}
				}
				out := complete(child, report)
				out.NativeEvidence = ref
				return out, nil
			})
			r.Bind()
			e.BeforeLeaf, e.AfterLeaf = nil, nil
			out, err := e.Execute(t.Context(), req)
			switch mode {
			case "default", "disabled", "custom", "empty", "assignment":
				if err != nil || !out.Complete || out.Report["selection_digest"] == nil {
					t.Fatal(err, out.State, out.Error)
				}
				if mode == "disabled" && (reads != 0 || out.Report["source"] != "override") {
					t.Fatal(reads, out.Report)
				}
				if mode == "default" || mode == "disabled" {
					if calls != 0 {
						t.Fatal(calls)
					}
				} else if calls != 1 || out.Report["selection_receipt"] == nil {
					t.Fatal(calls)
				}
			default:
				if err == nil || out.Complete {
					t.Fatal("accepted", mode)
				}
				if mode == "wrong-pr" || mode == "bad-options" {
					if reads != 0 || calls != 0 {
						t.Fatal(reads, calls)
					}
				} else if calls != 1 {
					t.Fatal(calls, err)
				}
			}
		})
	}
}
