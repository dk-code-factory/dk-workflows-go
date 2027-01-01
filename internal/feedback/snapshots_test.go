package feedback

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConversationSnapshot(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stable", "empty", "duplicate", "bad-page", "edited", "changing", "head", "subject", "count", "digest", "artifact", "outside", "invalid-flag"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const pr = "https://github.com/o/r/pull/1"
			head := strings.Repeat("a", 40)
			rounds := 0
			s := Snapshots{Directory: t.TempDir(), Locations: storage.Locations{Home: t.TempDir()}, Repository: "github.com/o/r", PR: pr}
			s.API = readAPI(func(path string) (any, error) {
				switch path {
				case "repos/o/r/pulls/1/reviews?per_page=100&page=1":
					rounds++
					if mode == "empty" {
						return []any{}, nil
					}
					if mode == "bad-page" {
						return value.Map{}, nil
					}
					list := []any{}
					for i := 101; i >= 2; i-- {
						list = append(list, value.Map{"id": i, "node_id": "N", "submitted_at": "now", "commit_id": head, "state": "COMMENTED", "body": "review"})
					}
					return list, nil
				case "repos/o/r/pulls/1/reviews?per_page=100&page=2":
					id := 1
					if mode == "duplicate" {
						id = 2
					}
					return []any{value.Map{"id": id, "body": nil}}, nil
				case "repos/o/r/issues/1/comments?per_page=100&page=1":
					if mode == "empty" {
						return []any{}, nil
					}
					body := "Ā <tag> \u2028 \\u2029"
					if mode == "changing" || mode == "edited" && rounds == 1 {
						body = fmt.Sprint(rounds)
					}
					return []any{value.Map{"id": 1, "user": value.Map{"login": "owner"}, "body": body, "updated_at": "later"}}, nil
				case "repos/o/r/pulls/1":
					live := head
					if mode == "head" {
						live = strings.Repeat("b", 40)
					}
					return value.Map{"number": 1, "html_url": pr, "head": value.Map{"sha": live}}, nil
				}
				return nil, fmt.Errorf("unexpected path %s", path)
			})
			snapshot := value.Map{"complete": true, "pullRequest": value.Map{"number": 1, "url": pr, "headRefOid": head}, "itemCount": 0, "items": []any{}, "itemsSha256": value.Hash([]byte("[]")), "threads": []any{}, "threadCount": 0}
			input := value.Map{"snapshot": snapshot}
			switch mode {
			case "subject":
				value.Obj(snapshot["pullRequest"])["url"] = pr + "0"
			case "count":
				snapshot["itemCount"] = 1
			case "digest":
				snapshot["itemsSha256"] = "stale"
			case "invalid-flag":
				input["artifact"] = "false"
			case "outside":
				s.Locations.Home = s.Directory
				input["artifact"] = true
			case "artifact":
				receipt, err := s.save("threads", snapshot)
				if err != nil {
					t.Fatal(err)
				}
				input["snapshot"], input["artifact"] = receipt, true
			}
			got, err := s.Conversation(ctx, input)
			switch mode {
			case "stable", "edited", "empty", "artifact":
				if err != nil {
					t.Fatal(err)
				}
			default:
				if err == nil {
					t.Fatal("accepted", mode)
				}
				if mode == "changing" && rounds != 3 {
					t.Fatal(rounds)
				}
				return
			}
			if mode == "edited" && rounds != 3 || mode != "edited" && rounds != 2 {
				t.Fatal(rounds)
			}
			if mode == "artifact" {
				receipt := got
				got, err = s.load("conversation", receipt)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.load("conversation", value.Merge(receipt, value.Map{"sourceReferences": []any{}})); err == nil {
					t.Fatal("accepted wrong references")
				}
				if err = os.WriteFile(value.String(receipt["path"]), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = s.load("conversation", receipt); err == nil {
					t.Fatal("accepted damaged content")
				}
			}
			digest := got["sha256"]
			delete(got, "sha256")
			actual, err := snapshotHash(got)
			if err != nil || digest != actual {
				t.Fatal(digest, actual, err)
			}
			items := value.List(got["items"])
			if mode == "empty" {
				if items == nil || len(items) != 0 {
					t.Fatal(items)
				}
				return
			}
			if len(items) != 102 || value.Obj(items[0])["reference"] != "pullrequestreview-1" || value.Obj(items[0])["text"] != "" || value.Obj(items[1])["commitId"] != head || value.Obj(items[101])["reference"] != "issuecomment-1" || value.Obj(items[101])["author"] != "owner" {
				t.Fatal("incorrect conversation ordering or fields")
			}
			body, err := encoded(value.Obj(items[101])["text"])
			if err != nil || string(body) != "\"Ā <tag> \u2028 \\\\u2029\"" {
				t.Fatal(string(body), err)
			}
		})
	}
}
