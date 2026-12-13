package decisions

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRevalidateChecksEveryConsumedEndpointVersion(t *testing.T) {
	t.Parallel()
	for _, currentFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "current-first", false: "older-first"}[currentFirst], func(t *testing.T) {
			t.Parallel()
			s, _ := fixture(t)
			ctx := context.Background()
			endpoint := "repos/owner/repo/issues/comments/101"
			latest := value.Map{"body": "current rationale"}
			oldBytes, _ := value.Canonical(value.Map{"body": "older rationale"})
			newBytes, _ := value.Canonical(latest)
			old, err := s.Capture(ctx, Source{ID: "old", Kind: "comment", Endpoint: endpoint, Author: "github:42", CheckedAt: now()}, oldBytes)
			if err != nil {
				t.Fatal(err)
			}
			current, err := s.Capture(ctx, Source{ID: "current", Kind: "comment", Endpoint: endpoint, Author: "github:42", CheckedAt: now()}, newBytes)
			if err != nil {
				t.Fatal(err)
			}
			d := decision("d", scoped("src"))
			d.Sources = []string{old.ID}
			put(t, s, d)
			calls := 0
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" || path != endpoint {
					t.Fatalf("unexpected request %s %s", method, path)
				}
				calls++
				return latest, nil
			})
			ids := []string{current.ID, old.ID}
			if !currentFirst {
				ids[0], ids[1] = ids[1], ids[0]
			}
			if err = (Evidence{Store: s, API: api}).Revalidate(ctx, ids); err == nil {
				t.Fatal("obsolete consumed source accepted")
			}
			c, err := s.Read("")
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || !c.Sources[old.ID].Stale || c.Sources[current.ID].Stale || c.Coverage.Candidates[d.ID] != "origins" {
				t.Fatal("every consumed version must be checked using one fetch", calls, c)
			}
		})
	}
}

func TestBootstrapCompletionPreservesConcurrentInvalidation(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	ctx := context.Background()
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	git(t, dir, "commit", "--allow-empty", "-m", "empty source")
	r := Controller{Store: s, Directory: dir, Budget: 100}
	if _, err := r.Inventory(ctx, "HEAD"); err != nil {
		t.Fatal(err)
	}
	proof(t, s, "proof", "user", "retained explicit rationale")
	d := decision("d", scoped("src"))
	put(t, s, d)
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.Candidates[d.ID] = "accepted"
		c.Coverage.Questions = []Question{{ID: "boundary", Kind: "boundary", Text: "Inspect the boundary"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := &fixtureInvestigator{calls: map[string]int{}}
	r.Worker = investigatorFunc(func(ctx context.Context, phase string, input value.Map) (value.Map, error) {
		if phase == "boundary" {
			// Revalidation can reopen a candidate after its loop has finished.
			_, err := s.Update(ctx, "", func(c *Catalog) error {
				c.Coverage.Candidates[d.ID] = "origins"
				c.Coverage.Complete = false
				return nil
			})
			return value.Map{"settled": true, "explanation": "boundary inspected"}, err
		}
		return w.Investigate(ctx, phase, input)
	})
	c, err := r.Bootstrap(ctx, "HEAD")
	if err == nil || c.Coverage.Complete {
		t.Fatal("pending investigation marked complete", c.Coverage, err)
	}
	c, err = r.Bootstrap(ctx, "HEAD")
	if err != nil || !c.Coverage.Complete || w.calls["origins"] != 1 || w.calls["verify"] != 1 {
		t.Fatal("same-commit resume skipped invalidated candidate", c.Coverage, w.calls, err)
	}
}

func TestFindStatementsPreservesUnicodeOriginalOffsets(t *testing.T) {
	t.Parallel()
	for _, letter := range []string{"Ⱥ", "K", "中"} {
		for name, suffix := range map[string]string{"end-of-statement": "", "long-suffix": strings.Repeat("中", 200)} {
			t.Run(letter+"/"+name, func(t *testing.T) {
				t.Parallel()
				s, _ := fixture(t)
				text := strings.Repeat(letter, 200) + " target rationale " + suffix
				// Retain the exact JSON statement format captured from GitHub.
				body, _ := value.Canonical(value.Map{"body": text})
				_, err := s.Capture(context.Background(), Source{ID: "unicode", Kind: "comment", URL: "https://github.com/owner/repo/pull/1#issuecomment-1", Author: "github:42", CheckedAt: now()}, body)
				if err != nil {
					t.Fatal(err)
				}
				result, err := (Evidence{Store: s}).FindStatements(context.Background(), 1, "target", 0)
				if err != nil {
					t.Fatal(err)
				}
				matches := result["matches"].([]value.Map)
				if len(matches) != 1 {
					t.Fatal(result)
				}
				snippet := value.String(matches[0]["snippet"])
				offset := matches[0]["statement_offset"].(int)
				if !utf8.ValidString(snippet) || !strings.Contains(snippet, "target") || !strings.HasPrefix(text[offset:], snippet) {
					t.Fatal("snippet no longer addresses original bytes", offset, snippet)
				}
			})
		}
	}
}
