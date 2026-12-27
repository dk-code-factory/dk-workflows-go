package publication

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const suggestionPR = "https://github.com/o/r/pull/1"
const suggestionPath = "tests/integration/_schema.py"

type suggestionFixture struct {
	head, body, mode, before, after, state, branch, headRepo string
	actor                                                    int
	allowed, valid, lost, race                               bool
	writes                                                   int
	commits                                                  map[string]value.Map
}

func newSuggestionFixture() *suggestionFixture {
	return &suggestionFixture{head: strings.Repeat("a", 40), body: "Change the rethrow path to return self.RETHROW, None, None.", mode: "100644", before: "return self.RETHROW, None\n", after: "return self.RETHROW, None, None\n", state: "open", branch: "topic", headRepo: "o/fork", actor: 7, allowed: true, valid: true, commits: map[string]value.Map{}}
}
func (f *suggestionFixture) publisher() SuggestionPublisher {
	return SuggestionPublisher{GitHubPublisher: GitHubPublisher{API: gitHubAPI(f.call), Authorize: func(context.Context, string, value.Map) error {
		if !f.allowed {
			return errors.New("permission withdrawn")
		}
		return nil
	}}, Validate: func(_ context.Context, request value.Map) error {
		if !f.valid || request["validation"] != "ci" {
			return errors.New("validation policy denies commit")
		}
		return nil
	}}
}
func (f *suggestionFixture) call(_ context.Context, method, path string, request value.Map) (any, error) {
	if method == "POST" && path == "graphql" {
		f.writes++
		input := value.Obj(value.Obj(request["variables"])["input"])
		branch := value.Obj(input["branch"])
		if request["query"] != commitSuggestionMutation || branch["repositoryNameWithOwner"] != "o/fork" || branch["branchName"] != "topic" {
			return nil, errors.New("mutation target differs from PR head repository")
		}
		if f.race {
			f.head = strings.Repeat("d", 40)
		}
		if input["expectedHeadOid"] != f.head {
			return value.Map{"errors": []any{value.Map{"message": "head changed"}}}, nil
		}
		message := value.Obj(input["message"])
		files := []any{}
		for _, item := range value.List(value.Obj(input["fileChanges"])["additions"]) {
			file := value.Obj(item)
			data, err := base64.StdEncoding.DecodeString(value.String(file["contents"]))
			if err != nil {
				return nil, err
			}
			files = append(files, value.Map{"filename": file["path"], "sha": blobID(data), "status": "modified"})
		}
		id := strings.Repeat("c", 40)
		f.commits[id] = value.Map{"sha": id, "parents": []any{value.Map{"sha": f.head}}, "author": value.Map{"id": f.actor}, "commit": value.Map{"message": value.String(message["headline"]) + "\n\n" + value.String(message["body"])}, "files": files}
		f.head = id
		if f.lost {
			return nil, errors.New("response lost after commit")
		}
		return value.Map{"data": value.Map{"createCommitOnBranch": value.Map{"commit": value.Map{"oid": id, "url": "https://github.com/o/fork/commit/" + id}}}}, nil
	}
	if method != "GET" {
		return nil, fmt.Errorf("unexpected write %s %s", method, path)
	}
	switch {
	case path == "repos/o/r/pulls/1":
		return value.Map{"number": 1, "html_url": suggestionPR, "state": f.state, "merged": false, "draft": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": f.head, "ref": f.branch, "repo": value.Map{"full_name": f.headRepo}}, "base": value.Map{"sha": strings.Repeat("b", 40), "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
	case path == "repos/"+f.headRepo+"/git/ref/heads/"+f.branch:
		return value.Map{"object": value.Map{"sha": f.head}}, nil
	case path == "repos/o/r/git/ref/heads/main":
		return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
	case path == "repos/o/r/pulls/comments/4902140698":
		return value.Map{"id": 4902140698, "html_url": suggestionPR + "#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/o/r/pulls/1", "user": value.Map{"login": "github-code-quality[bot]"}, "body": f.body, "updated_at": "2026-12-13T03:52:06Z", "path": suggestionPath, "commit_id": strings.Repeat("a", 40), "side": "RIGHT", "line": 1}, nil
	case path == "user":
		return value.Map{"id": f.actor, "login": fmt.Sprintf("user%d", f.actor)}, nil
	case strings.HasPrefix(path, "repos/o/fork/git/trees/"):
		id := strings.TrimPrefix(path, "repos/o/fork/git/trees/")
		entry := value.Map{"path": "tests", "type": "tree", "mode": "040000", "sha": strings.Repeat("1", 40)}
		if id == strings.Repeat("1", 40) {
			entry["path"], entry["sha"] = "integration", strings.Repeat("2", 40)
		}
		if id == strings.Repeat("2", 40) {
			entry = value.Map{"path": "_schema.py", "type": "blob", "mode": f.mode, "sha": blobID([]byte(f.before))}
		}
		if f.commits[id] != nil {
			entry["sha"] = strings.Repeat("3", 40)
		}
		if id == strings.Repeat("3", 40) {
			entry["path"], entry["sha"] = "integration", strings.Repeat("4", 40)
		}
		if id == strings.Repeat("4", 40) {
			entry = value.Map{"path": "_schema.py", "type": "blob", "mode": f.mode, "sha": blobID([]byte(f.after))}
		}
		return value.Map{"truncated": false, "tree": []any{entry}}, nil
	case strings.HasPrefix(path, "repos/o/fork/git/blobs/"):
		content := f.before
		if strings.HasSuffix(path, blobID([]byte(f.after))) {
			content = f.after
		}
		return value.Map{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}, nil
	case strings.HasPrefix(path, "repos/o/fork/commits/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "repos/o/fork/commits/"), "?per_page=100")
		if c := f.commits[id]; c != nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("unexpected API request %s %s", method, path)
}
func prepareSuggestion(t *testing.T, f *suggestionFixture, j Journal, native bool) (SuggestionPublisher, string) {
	t.Helper()
	if native {
		f.body = "```suggestion\n" + strings.TrimSuffix(f.after, "\n") + "\n```"
	}
	p := f.publisher()
	snapshot, err := p.InspectSuggestion(context.Background(), suggestionPR, 4902140698)
	if err != nil {
		t.Fatal(err)
	}
	r := value.Map{"kind": "commit-suggestion", "pr": suggestionPR, "head": snapshot["head"], "source_hash": snapshot["source_hash"], "comment_id": 4902140698, "reason": "Verified the retry policy contract and current call sites.", "message": "Fix retry policy return value", "validation": "ci"}
	if !native {
		r["changes"] = []any{value.Map{"path": suggestionPath, "before": f.before, "after": f.after}}
	}
	expected, request, err := p.Prepare(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	op, err := j.Prepare(context.Background(), "commit-suggestion", suggestionPR, expected, request)
	if err != nil {
		t.Fatal(err)
	}
	return p, value.String(op["operation"])
}

func TestSuggestionCommitNativeAndProse(t *testing.T) {
	t.Parallel()
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprint(native), func(t *testing.T) {
			t.Parallel()
			f, j := newSuggestionFixture(), journal(t)
			p, operation := prepareSuggestion(t, f, j, native)
			result, err := j.Execute(context.Background(), operation, p, false)
			if err != nil || result["status"] != "verified" || f.writes != 1 || value.Obj(result["receipt"])["validation"] != "pending" || value.Obj(result["receipt"])["source"] != suggestionPR+"#discussion_r4902140698" {
				t.Fatal(result, err, f.writes)
			}
			retained, _ := j.Load(operation)
			change := value.Obj(value.List(value.Obj(value.Obj(retained["request"])["approved"])["changes"])[0])
			if change["before"] != nil || !value.Text(change["before_blob"]) {
				t.Fatal("journal duplicated derivable source file bytes", change)
			}
			if !strings.Contains(value.String(value.Obj(f.commits[f.head]["commit"])["message"]), "Suggestion: "+suggestionPR) {
				t.Fatal("commit lost source link")
			}
			if _, err := j.Execute(context.Background(), operation, p, false); err != nil || f.writes != 1 {
				t.Fatal("verified operation resent", err, retained)
			}
		})
	}
}

func TestSuggestionLostResponseRecoversAcrossReopen(t *testing.T) {
	t.Parallel()
	f, j := newSuggestionFixture(), journal(t)
	p, operation := prepareSuggestion(t, f, j, false)
	f.lost = true
	if _, err := j.Execute(context.Background(), operation, p, false); err == nil {
		t.Fatal("lost response was reported successful")
	}
	retained, _ := j.Load(operation)
	if retained["status"] != "pending" {
		t.Fatal(retained)
	}
	reopened := Journal{Root: j.Root}
	if _, err := reopened.Prepare(context.Background(), "reply-inline", suggestionPR, value.Map{}, value.Map{}); err == nil {
		t.Fatal("pending commit permitted another action")
	}
	result, err := reopened.Execute(context.Background(), operation, p, true)
	if err != nil || result["status"] != "verified" || f.writes != 1 {
		t.Fatal(result, err, f.writes)
	}
}

func TestSuggestionRechecksBeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"head", "source", "permission", "actor", "validation", "file", "branch", "repository", "closed"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f, j := newSuggestionFixture(), journal(t)
			p, operation := prepareSuggestion(t, f, j, false)
			switch change {
			case "head":
				f.head = strings.Repeat("d", 40)
			case "source":
				f.body += " edited"
			case "permission":
				f.allowed = false
			case "actor":
				f.actor++
			case "validation":
				f.valid = false
			case "file":
				f.before += "other code\n"
			case "branch":
				f.branch = "another-branch"
			case "repository":
				f.headRepo = "other/repo"
			case "closed":
				f.state = "closed"
			}
			if _, err := j.Execute(context.Background(), operation, p, false); err == nil || f.writes != 0 {
				t.Fatal("stale commit dispatched", err, f.writes)
			}
			retained, _ := j.Load(operation)
			if retained["status"] != "prepared" {
				t.Fatal("pre-dispatch failure consumed send", retained)
			}
		})
	}
}

func TestSuggestionBranchLeaseAndUncertainRecovery(t *testing.T) {
	t.Parallel()
	f, j := newSuggestionFixture(), journal(t)
	p, operation := prepareSuggestion(t, f, j, false)
	f.race = true
	if _, err := j.Execute(context.Background(), operation, p, false); err == nil {
		t.Fatal("head lease was ignored")
	}
	f.race = false
	if _, err := j.Execute(context.Background(), operation, p, false); err == nil || f.writes != 1 {
		t.Fatal("uncertain mutation resent", err, f.writes)
	}
}

func TestSuggestionReceiptCannotSubstituteAnotherCommit(t *testing.T) {
	t.Parallel()
	for _, mismatch := range []string{"author", "message", "files", "sha", "parents", "mode"} {
		t.Run(mismatch, func(t *testing.T) {
			t.Parallel()
			f, j := newSuggestionFixture(), journal(t)
			p, operation := prepareSuggestion(t, f, j, false)
			f.lost = true
			_, _ = j.Execute(context.Background(), operation, p, false)
			commit := f.commits[f.head]
			switch mismatch {
			case "author":
				commit["author"] = value.Map{"id": 999}
			case "message":
				value.Obj(commit["commit"])["message"] = "other message"
			case "files":
				commit["files"] = append(value.List(commit["files"]), value.Map{"filename": "foreign", "sha": strings.Repeat("0", 40), "status": "modified"})
			case "sha":
				value.Obj(value.List(commit["files"])[0])["sha"] = strings.Repeat("0", 40)
			case "parents":
				commit["parents"] = append(value.List(commit["parents"]), value.Map{"sha": strings.Repeat("f", 40)})
			case "mode":
				f.mode = "100755"
			}
			if _, err := j.Execute(context.Background(), operation, p, true); err == nil || f.writes != 1 {
				t.Fatal("accepted substitute commit", err)
			}
		})
	}
}

func TestSuggestionDismissalRequiresWebSession(t *testing.T) {
	t.Parallel()
	f := newSuggestionFixture()
	for _, native := range []bool{false, true} {
		if native {
			f.body = "```suggestion\nx\n```"
		}
		p := f.publisher()
		snapshot, err := p.InspectSuggestion(context.Background(), suggestionPR, 4902140698)
		if err != nil {
			t.Fatal(err)
		}
		result, err := p.DismissSuggestion(context.Background(), suggestionPR, 4902140698, value.String(snapshot["source_hash"]), "The existing return contract is intentional.")
		if err != nil || result["status"] != "web_session_required" || result["dismissed"] != false || !value.Text(result["reason"]) || f.writes != 0 {
			t.Fatal(result, err)
		}
		if _, err := p.DismissSuggestion(context.Background(), suggestionPR, 4902140698, "old hash", "Not relevant."); err == nil {
			t.Fatal("dismissed stale source")
		}
		if _, err := p.DismissSuggestion(context.Background(), suggestionPR, 4902140698, value.String(snapshot["source_hash"]), " "); err == nil {
			t.Fatal("dismissed without a reason")
		}
	}
}

func TestNativeSuggestionRangeAndDeletion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		before, replacement, after string
		start, end                 int
	}{
		{"one\ntwo\nthree\n", "replacement", "one\nreplacement\nthree\n", 2, 2},
		{"one\ntwo\nthree\n", "", "one\n", 2, 3},
		{"one\ntwo", "replacement", "one\nreplacement", 2, 2},
		{"one\r\ntwo", "new\nlines", "one\r\nnew\r\nlines", 2, 2},
		{"one\r\ntwo\r\nthree", "new\nlines", "one\r\nnew\r\nlines", 2, 3},
		{"one\r\ntwo\r\n", "new\nlines", "one\r\nnew\r\nlines\r\n", 2, 2},
	} {
		s := github.Suggestion{Path: "test.py", Side: "RIGHT", StartLine: test.start, Line: test.end, Replacement: &test.replacement}
		change, err := NativeSuggestionChange(s, test.before)
		if err != nil || change["after"] != test.after {
			t.Fatal(change, err)
		}
	}
}

func TestSuggestionValidationAndUnsupportedModes(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	validator := SuggestionCIValidation(config.Loader{Locations: loc}, "github.com/o/r", "", nil)
	for _, mode := range []any{nil, "local", value.Map{"mode": "ci", "passed": true}} {
		if err := validator(context.Background(), value.Map{"validation": mode}); err == nil {
			t.Fatal("unverified policy accepted", mode)
		}
	}
	if err := validator(context.Background(), value.Map{"validation": "ci"}); err != nil {
		t.Fatal(err)
	}
	validator = SuggestionCIValidation(config.Loader{Locations: loc}, "github.com/o/r", "", value.Map{"additional_validation_commands": []any{[]any{"go", "test", "./..."}}})
	if err := validator(context.Background(), value.Map{"validation": "ci"}); err == nil {
		t.Fatal("configured commands silently skipped")
	}
	for _, mode := range []string{"100755", "120000", "160000"} {
		f := newSuggestionFixture()
		f.mode = mode
		if _, err := f.publisher().textFile(context.Background(), "o/fork", f.head, suggestionPath); err == nil {
			t.Fatal("unsupported file mode accepted", mode)
		}
	}
}

func TestSuggestionChangedProseKeepsHistoricalReceipt(t *testing.T) {
	t.Parallel()
	f, j := newSuggestionFixture(), journal(t)
	p, operation := prepareSuggestion(t, f, j, false)
	if _, err := j.Execute(context.Background(), operation, p, false); err != nil {
		t.Fatal(err)
	}
	f.body += " edited"
	if _, err := j.Execute(context.Background(), operation, p, true); err == nil || f.writes != 1 {
		t.Fatal("edited source accepted", err)
	}
	retained, err := j.Load(operation)
	if err != nil || retained["status"] != "verified" || retained["receipt"] == nil {
		t.Fatal("lost historical receipt", retained, err)
	}
}

func TestDismissalChecksPRWithoutWebSession(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"dismiss", "prepare-dismiss"} {
		_, err := (SuggestionActions{}).Execute(context.Background(), action, suggestionPR, value.Map{"pr": "other", "comment_id": 12})
		if err == nil || !strings.Contains(err.Error(), "PR disagrees") {
			t.Fatal(action, err)
		}
	}
}
