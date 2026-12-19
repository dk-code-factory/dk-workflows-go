package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDiscussionEvidenceComponentPagesCompleteSources(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	const url = "https://github.com/owner/repo/pull/1"
	pull := value.Map{"number": 1, "html_url": url, "title": "Parser", "body": strings.Repeat("Preserve bytes.\n", 1000), "state": "open", "user": value.Map{"id": 42}, "head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "owner/repo"}}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "owner/repo"}}}
	comments := make([]any, 101)
	for i := range comments {
		comments[i] = value.Map{"id": i + 1, "body": "Review parser behavior", "html_url": fmt.Sprintf("%s#issuecomment-%d", url, i+1), "user": value.Map{"id": 42}}
	}
	pages := 0
	api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch {
		case method == "GET" && path == "repos/owner/repo/pulls/1":
			return pull, nil
		case path == "repos/owner/repo/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "target"}}, nil
		case strings.HasPrefix(path, "repos/owner/repo/issues/1/comments?"):
			pages++
			if strings.HasSuffix(path, "page=1") {
				return comments[:100], nil
			}
			if strings.HasSuffix(path, "page=2") {
				return comments[100:], nil
			}
		case strings.Contains(path, "/reviews?") || strings.HasPrefix(path, "repos/owner/repo/pulls/1/comments?"):
			return []any{}, nil
		case path == "graphql":
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": url, "headRefOid": "head", "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
		}
		return nil, fmt.Errorf("unexpected evidence request: %s %s", method, path)
	})
	e := Evidence{Store: s, API: api}
	result, err := e.Pull(context.Background(), 1)
	if err != nil || pages != 2 {
		t.Fatal("collector did not consume both discussion pages", result, err, pages)
	}
	catalog, err := s.Read("")
	if err != nil {
		t.Fatal(err)
	}
	foundLargeSource := false
	for id, source := range catalog.Sources {
		var data []byte
		for offset := 0; ; {
			page, err := e.Proof(id, offset)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(page)
			if err != nil || len(encoded) > PageBytes {
				t.Fatal("proof exceeded page bound", len(encoded), err)
			}
			chunk, err := base64.StdEncoding.DecodeString(value.String(page["data"]))
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, chunk...)
			if next, ok := page["next_offset"]; ok {
				offset = value.Int(next)
			} else {
				break
			}
		}
		if value.Hash(data) != source.SHA256 {
			t.Fatal("proof paging lost original source bytes", id)
		}
		foundLargeSource = foundLargeSource || len(data) > PageBytes
	}
	if len(catalog.Sources) != 103 || !foundLargeSource {
		t.Fatal("discussion provenance or large-source coverage missing", len(catalog.Sources), foundLargeSource)
	}
}
