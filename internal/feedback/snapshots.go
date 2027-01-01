package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Snapshots struct {
	API                       github.API
	Locations                 storage.Locations
	Directory, Repository, PR string
}

const artifact = "dk-pr-snapshot-v1"
const snapshotLimit = 64 << 20

// The upstream snapshot contract hashes compact UTF-8, including literal
// Unicode line separators. The workflow's general canonical format uses ASCII.
func encoded(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	data := bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
	out := data[:0]
	for len(data) > 0 {
		if data[0] == '\\' && len(data) > 1 {
			if bytes.HasPrefix(data, []byte("\\u2028")) || bytes.HasPrefix(data, []byte("\\u2029")) {
				out = append(out, 0xe2, 0x80, 0xa8+data[5]-'8')
				data = data[6:]
			} else {
				out = append(out, data[:2]...)
				data = data[2:]
			}
		} else {
			out = append(out, data[0])
			data = data[1:]
		}
	}
	return out, nil
}

func snapshotHash(v any) (string, error) {
	b, err := encoded(v)
	if err != nil {
		return "", err
	}
	return value.Hash(b), nil
}

func (s Snapshots) root() (string, error) {
	base, err := s.Locations.Path("operations")
	if err != nil {
		return "", err
	}
	return storage.PrivateRoot(base, s.Directory)
}

func (s Snapshots) receipt(kind, path string, data []byte, snapshot value.Map) (value.Map, error) {
	pr := value.Obj(snapshot["pullRequest"])
	subject, err := tasks.Identity(s.Repository, value.String(pr["url"]))
	if err != nil || !strings.EqualFold(value.String(subject["pr"]), s.PR) || !value.Text(pr["headRefOid"]) {
		return nil, errors.New("snapshot subject mismatch")
	}
	refs := []any{}
	receipt := value.Merge(subject, value.Map{"contract": artifact, "kind": kind, "complete": true, "head": pr["headRefOid"], "path": path, "sha256": value.Hash(data), "bytes": len(data), "itemCount": snapshot["itemCount"]})
	if kind == "threads" {
		receipt["threadCount"] = snapshot["threadCount"]
		for _, raw := range value.List(snapshot["threads"]) {
			thread := value.Obj(raw)
			comments := []any{}
			for _, c := range value.List(thread["comments"]) {
				comments = append(comments, value.Obj(c)["reference"])
			}
			refs = append(refs, value.Map{"reference": thread["id"], "comments": comments})
		}
	} else {
		receipt["reviewCount"], receipt["commentCount"] = snapshot["reviewCount"], snapshot["commentCount"]
		for _, item := range value.List(snapshot["items"]) {
			refs = append(refs, value.Obj(item)["reference"])
		}
	}
	receipt["sourceReferences"] = refs
	return receipt, nil
}

func (s Snapshots) save(kind string, snapshot value.Map) (value.Map, error) {
	data, err := encoded(snapshot)
	if err != nil || len(data) > snapshotLimit {
		return nil, errors.New("invalid or oversized snapshot")
	}
	dir, err := s.allocate()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, kind+".json")
	receipt, err := s.receipt(kind, path, data, snapshot)
	if err != nil {
		return nil, err
	}
	if err = storage.Atomic(path, data); err != nil {
		return nil, err
	}
	return receipt, nil
}

func (s Snapshots) load(kind string, input value.Map) (value.Map, error) {
	if input["contract"] == nil {
		return input, nil
	}
	path := value.String(input["path"])
	if err := s.owned(path, kind+".json"); err != nil {
		return nil, err
	}
	data, mode, err := storage.ReadRegular(path, snapshotLimit)
	if err != nil || mode.Perm()&0077 != 0 || input["sha256"] != value.Hash(data) || !value.Equal(input["bytes"], len(data)) {
		return nil, errors.New("snapshot artifact changed or not private")
	}
	snapshot, err := value.Object(data)
	if err != nil {
		return nil, err
	}
	expected, err := s.receipt(kind, path, data, snapshot)
	if err != nil || !value.Equal(expected, input) {
		return nil, errors.New("snapshot receipt mismatch")
	}
	return snapshot, nil
}

func normalizeTop(rows []any, review bool) ([]any, error) {
	items := []any{}
	seen := map[int]bool{}
	for _, raw := range rows {
		row := value.Obj(raw)
		id := value.Int(row["id"])
		if id <= 0 || seen[id] || !value.Equal(row["id"], id) {
			return nil, errors.New("missing or duplicate PR conversation identity")
		}
		seen[id] = true
		item := value.Map{"id": id, "nodeId": row["node_id"], "resolvable": false, "author": value.Obj(row["user"])["login"], "text": value.String(row["body"]), "url": row["html_url"]}
		if review {
			item["reference"], item["kind"], item["replyKind"] = "pullrequestreview-"+strconv.Itoa(id), "review", "unclassified"
			item["createdAt"], item["state"], item["commitId"] = row["submitted_at"], row["state"], row["commit_id"]
		} else {
			item["reference"], item["kind"], item["replyKind"] = "issuecomment-"+strconv.Itoa(id), "issue_comment", "issue_comment"
			item["createdAt"], item["updatedAt"] = row["created_at"], row["updated_at"]
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b any) int { return value.Int(value.Obj(a)["id"]) - value.Int(value.Obj(b)["id"]) })
	return items, nil
}

func (s Snapshots) Conversation(ctx context.Context, input value.Map) (value.Map, error) {
	if flag, exists := input["artifact"]; exists {
		if _, ok := flag.(bool); !ok {
			return nil, errors.New("artifact must be boolean")
		}
	}
	snapshot, err := s.load("threads", value.Obj(input["snapshot"]))
	if err != nil {
		return nil, err
	}
	items := value.List(snapshot["items"])
	hash, err := snapshotHash(items)
	pr := value.Obj(snapshot["pullRequest"])
	subject, identityErr := tasks.Identity(s.Repository, s.PR)
	number := value.Int(pr["number"])
	if err != nil || identityErr != nil || snapshot["complete"] != true || items == nil || snapshot["itemsSha256"] != hash || !value.Equal(snapshot["itemCount"], len(items)) || !strings.EqualFold(value.String(pr["url"]), value.String(subject["pr"])) || !value.Text(pr["headRefOid"]) || number <= 0 || !value.Equal(pr["number"], number) || !strings.HasSuffix(value.String(subject["pr"]), "/"+strconv.Itoa(number)) {
		return nil, errors.New("complete matching thread snapshot with valid item count and digest required")
	}
	repo := strings.SplitN(value.String(subject["repository"]), "/", 2)[1]
	prior := ""
	for range 3 {
		read := func(collection, resource string, review bool) ([]any, error) {
			rows, err := github.Pages(ctx, s.API, fmt.Sprintf("repos/%s/%s/%d/%s", repo, collection, number, resource), "")
			if err != nil {
				return nil, err
			}
			return normalizeTop(rows, review)
		}
		reviews, err := read("pulls", "reviews", true)
		if err != nil {
			return nil, err
		}
		comments, err := read("issues", "comments", false)
		if err != nil {
			return nil, err
		}
		raw, err := s.API.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/%d", repo, number), nil)
		if err != nil {
			return nil, err
		}
		live := value.Obj(raw)
		if !value.Equal(live["number"], number) || !strings.EqualFold(value.String(live["html_url"]), value.String(subject["pr"])) || value.Obj(live["head"])["sha"] != pr["headRefOid"] {
			return nil, errors.New("PR head changed since thread snapshot")
		}
		result := value.Map{"complete": true, "pullRequest": value.Map{"url": pr["url"], "headRefOid": pr["headRefOid"]}, "reviewCount": len(reviews), "commentCount": len(comments), "reviews": reviews, "comments": comments, "items": slices.Concat(reviews, comments), "itemCount": len(reviews) + len(comments)}
		if len(reviews)+len(comments) == 0 {
			result["items"] = []any{}
		}
		digest, err := snapshotHash(result)
		if err != nil {
			return nil, err
		}
		if prior == digest {
			result["sha256"] = digest
			if input["artifact"] == true {
				return s.save("conversation", result)
			}
			return result, nil
		}
		prior = digest
	}
	return nil, errors.New("top-level PR conversation changed during fetch")
}

func (s Snapshots) allocate() (string, error) {
	base, err := s.root()
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "workflow-")
}
func (s Snapshots) owned(path, filename string) error {
	base, err := s.root()
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	resolved, err := storage.PrivateRoot(dir, s.Directory)
	if err != nil || resolved != dir || filepath.Clean(path) != path || filepath.Dir(dir) != base || !strings.HasPrefix(filepath.Base(dir), "workflow-") || filepath.Base(path) != filename {
		return errors.New("snapshot outside private operation")
	}
	return nil
}
