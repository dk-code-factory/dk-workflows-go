package alternatives

import (
	"context"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type rejectionReader func(string) (any, error)

func (read rejectionReader) Call(_ context.Context, method, path string, _ value.Map) (any, error) {
	if method != "GET" {
		return nil, fmt.Errorf("unexpected %s", method)
	}
	return read(path)
}

func TestReconcileRejection(t *testing.T) {
	t.Parallel()
	stages, _, add := legacyFixture(t)
	head := strings.Repeat("a", 40)
	add("assessment", value.Map{"required": true})
	add("comparison", legacyComparison())
	add("selection", value.Map{"mode": "auto", "confident": true, "sensitivity": "stable", "choice": "pr", "rejection_reasons": value.Map{"smallest": "lower score"}})
	alignment := add("alignment", value.Map{"alignment": "mismatch", "required_changes": "fix mismatch"})
	value.Obj(alignment["record"])["commits"] = value.Map{"head": head}
	verify := add("verification", value.Map{"disposition": "confirmed", "required_changes": "fix mismatch"})
	value.Obj(verify["record"])["commits"] = value.Map{"head": head}
	checkRejection(t, stages, false, 4)
}

func checkRejection(t *testing.T, stages value.Map, assessed bool, count int) {
	t.Helper()
	ctx := t.Context()
	head, newer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const pr = "https://github.com/o/r/pull/1"
	subject := value.Map{"repository": "github.com/o/r", "pr": pr}
	verify := value.Obj(stages["verification"])
	for _, mode := range []string{"current", "advanced", "moving", "pending", "wrong text", "comment", "wrong head", "inline", "dismissed", "changed actor", "same reviewer", "changed receipt"} {
		j := publication.Journal{Root: t.TempDir()}
		approved := value.Map{"kind": "post-review", "event": "REQUEST_CHANGES", "pr": pr, "head": head, "actor": "bot", "actor_id": 7, "body": "fix mismatch"}
		value.Obj(verify["record"])["native_handle"] = "verification"
		review := value.Map{"id": 42, "commit_id": head, "body": "fix mismatch", "state": "CHANGES_REQUESTED", "html_url": pr + "#pullrequestreview-42", "user": value.Map{"id": 7, "login": "bot"}}
		switch mode {
		case "wrong text":
			approved["body"] = "different"
		case "wrong head":
			approved["head"] = newer
		case "comment":
			approved["event"] = "COMMENT"
		case "inline":
			approved["comments"] = []any{value.Map{}}
		case "dismissed":
			review["state"] = "DISMISSED"
		case "changed actor":
			value.Obj(review["user"])["id"] = 8
		case "same reviewer":
			value.Obj(verify["record"])["native_handle"] = "alignment"
		}
		prepared, err := j.Prepare(ctx, "post-review", pr, value.Map{}, approved)
		if err != nil {
			t.Fatal(err)
		}
		path := value.String(prepared["operation"])
		op, err := j.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		op["status"] = "verified"
		op["intent"] = value.Map{"operation_id": op["operation_id"], "request_hash": op["request_hash"]}
		op["receipt"] = value.Map{"id": 42, "url": review["html_url"], "head": head, "comments": []any{}}
		if mode == "pending" {
			op["status"] = "pending"
			delete(op, "receipt")
		}
		if mode == "changed receipt" {
			value.Obj(op["receipt"])["id"] = 43
		}
		if err := storage.Write(path, op); err != nil {
			t.Fatal(err)
		}
		reads := 0
		api := rejectionReader(func(path string) (any, error) {
			switch path {
			case "repos/o/r/pulls/1":
				reads++
				live := head
				if mode == "advanced" || mode == "moving" && reads > 1 {
					live = newer
				}
				return value.Map{"number": 1, "html_url": pr, "user": value.Map{"id": 9}, "head": value.Map{"sha": live}, "base": value.Map{"sha": head, "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
			case "repos/o/r/git/ref/heads/main":
				return value.Map{"object": value.Map{"sha": head}}, nil
			case "repos/o/r/pulls/1/reviews?per_page=100&page=1":
				return []any{review}, nil
			case "repos/o/r/pulls/1/reviews/42/comments?per_page=100&page=1":
				return []any{}, nil
			}
			return nil, fmt.Errorf("unexpected %s", path)
		})
		result, err := observeRejection(ctx, subject, stages, j, path, api, assessed, false)
		if mode != "current" && mode != "advanced" {
			if err == nil {
				t.Fatal(mode, result)
			}
			continue
		}
		if err != nil || result["ordinary_review_complete"] != false || result["publicationAuthority"] != false || result["release_reviewers"] != (mode == "advanced") {
			t.Fatal(mode, result, err)
		}
		if mode == "current" && result["outcome"] != "alternatives_rejected" || mode == "advanced" && (result["outcome"] != "planned" || len(value.List(result["governing_evidence"])) != count) {
			t.Fatal(result)
		}

		if assessed {
			metadata := filepath.Join(t.TempDir(), "metadata")
			if err := storage.Write(metadata, value.Map{"body": "", "headRefOid": head}); err != nil {
				t.Fatal(err)
			}
			align := value.Obj(stages["alignment"])
			value.Obj(value.Obj(align["managed"])["definition"])["inputs"] = value.Map{"alternatives_current_pr": metadata}
			value.Obj(value.Obj(align["components"])["inputs"])["alternatives_current_pr"], err = tasks.Resource(metadata)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := observeRejection(ctx, subject, stages, j, path, api, true, true); (err == nil) != (mode == "current") {
				t.Fatal(mode, err)
			}
			if err := storage.Write(metadata, value.Map{"body": "changed", "headRefOid": head}); err != nil {
				t.Fatal(err)
			}
			if _, err := observeRejection(ctx, subject, stages, j, path, api, true, true); err == nil {
				t.Fatal("changed metadata accepted")
			}
		}
	}
}
