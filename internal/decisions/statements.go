package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (e Evidence) statement(src Source) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(e.Store.Root, "proofs", src.SHA256))
	if err != nil {
		return nil, err
	}
	if value.Hash(b) != src.SHA256 {
		return nil, errors.New("damaged original statement")
	}
	if body, ok := statementBody(b); ok {
		return body, nil
	}
	return b, nil
}

func statementBody(b []byte) ([]byte, bool) {
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		if body, ok := m["body"].(string); ok {
			return []byte(body), true
		}
	}
	return nil, false
}

// FindStatements searches captured proof text without delivering a large
// conversation index. It does not assert complete semantic recovery.
func (e Evidence) FindStatements(ctx context.Context, number int, query string, offset int) (value.Map, error) {
	if number < 1 || offset < 0 || len(query) > 4096 || strings.TrimSpace(query) == "" {
		return nil, errors.New("positive PR number, bounded query and nonnegative offset required")
	}
	c, err := e.Store.Read("")
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("https://%s/pull/%d", e.Store.Repository, number)
	terms := words(query)
	type hit struct {
		src             Source
		score, position int
		snippet         string
	}
	hits := []hit{}
	for _, src := range c.Sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if src.URL != prefix && !strings.HasPrefix(src.URL, prefix+"#") {
			continue
		}
		body, err := e.statement(src)
		if err != nil {
			return nil, err
		}
		text := string(body)
		seen := words(text)
		score := 0
		position := -1
		lower := strings.ToLower(text)
		for term := range terms {
			if seen[term] {
				score++
				if p := strings.Index(lower, term); p >= 0 && (position < 0 || p < position) {
					position = p
				}
			}
		}
		if score == 0 {
			continue
		}
		if position < 0 {
			position = 0
		}
		position = originalFoldOffset(text, position)
		start := position - 128
		if start < 0 {
			start = 0
		}
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		end := start + 384
		if end > len(body) {
			end = len(body)
		}
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		hits = append(hits, hit{src, score, start, strings.ToValidUTF8(text[start:end], "")})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].src.ID < hits[j].src.ID
	})
	if offset > len(hits) {
		return nil, errors.New("statement offset outside results")
	}
	end := offset + 4
	if end > len(hits) {
		end = len(hits)
	}
	out := []value.Map{}
	for _, h := range hits[offset:end] {
		out = append(out, value.Map{"source": h.src.ID, "author": h.src.Author, "kind": h.src.Kind, "stale": h.src.Stale, "snippet": h.snippet, "statement_offset": h.position, "original_sha256": h.src.SHA256})
	}
	r := value.Map{"matches": out, "total": len(hits), "matching": "lexical over captured statements; absence does not establish missing historical intent", "catalog_snapshot": Snapshot(c)}
	if end < len(hits) {
		r["next_offset"] = end
	}
	return bounded(r)
}

// strings.ToLower preserves rune count but can change UTF-8 byte widths.
// Convert its match position before slicing or reporting offsets in the original.
func originalFoldOffset(text string, folded int) int {
	offset := 0
	for original, r := range text {
		if offset >= folded {
			return original
		}
		offset += utf8.RuneLen(unicode.ToLower(r))
	}
	return len(text)
}
func (e Evidence) Statement(id string, offset int) (value.Map, error) {
	c, err := e.Store.Read("")
	if err != nil {
		return nil, err
	}
	src, ok := c.Sources[id]
	if !ok {
		return nil, errors.New("unknown statement")
	}
	body, err := e.statement(src)
	if err != nil {
		return nil, err
	}
	return statementPage(src, body, offset)
}

func statementPage(src Source, body []byte, offset int) (value.Map, error) {
	if offset < 0 || offset > len(body) {
		return nil, errors.New("invalid statement offset")
	}
	end := offset + 3072
	if end > len(body) {
		end = len(body)
	}
	r := value.Map{"source": src, "original_sha256": src.SHA256, "statement_sha256": value.Hash(body), "encoding": "base64", "data": base64.StdEncoding.EncodeToString(body[offset:end]), "offset": offset, "total_bytes": len(body)}
	if end < len(body) {
		r["next_offset"] = end
	}
	return bounded(r)
}
