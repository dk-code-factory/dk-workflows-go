package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// FeedbackProjection preserves every body and thread resolution while removing
// duplicate REST inline bodies already represented by GraphQL thread comments.
func FeedbackProjection(conversation value.Map) value.Map {
	result := value.Map{"comments": []any{}, "reviews": []any{}, "threads": []any{}, "orphan_inline": []any{}}
	copyComment := func(m value.Map) value.Map {
		return value.Map{"id": m["id"], "body": m["body"], "url": m["html_url"], "author": value.Obj(m["user"])["login"], "commit": m["commit_id"], "updated_at": m["updated_at"]}
	}
	for _, raw := range value.List(conversation["comments"]) {
		result["comments"] = append(value.List(result["comments"]), copyComment(value.Obj(raw)))
	}
	for _, raw := range value.List(conversation["reviews"]) {
		m := value.Obj(raw)
		r := copyComment(m)
		r["state"] = m["state"]
		result["reviews"] = append(value.List(result["reviews"]), r)
	}
	seen := map[string]bool{}
	for _, raw := range value.List(conversation["threads"]) {
		m := value.Obj(raw)
		r := value.Map{"id": m["id"], "path": m["path"], "line": m["line"], "isResolved": m["isResolved"], "isOutdated": m["isOutdated"], "comments": []any{}}
		for _, c := range value.List(m["comments"]) {
			item := value.Obj(c)
			url := value.String(item["url"])
			seen[url] = true
			r["comments"] = append(value.List(r["comments"]), value.Map{"id": item["id"], "body": item["body"], "url": url, "author": value.Obj(item["author"])["login"], "commit": item["commit"], "reply_to": item["replyTo"]})
		}
		result["threads"] = append(value.List(result["threads"]), r)
	}
	for _, raw := range value.List(conversation["inline_comments"]) {
		m := value.Obj(raw)
		if !seen[value.String(m["html_url"])] {
			r := copyComment(m)
			r["path"], r["line"] = m["path"], m["line"]
			result["orphan_inline"] = append(value.List(result["orphan_inline"]), r)
		}
	}
	return result
}

// Pages are bounded well below the pinned harnesses' tool-output limits.
// Splitting by runes preserves UTF-8 exactly, including long comment lines.
func evidencePages(data any) ([]string, error) {
	var text string
	if s, ok := data.(string); ok {
		text = s
	} else {
		b, e := json.Marshal(data)
		if e != nil {
			return nil, e
		}
		text = string(b)
	}
	runes := []rune(text)
	pages := []string{}
	for len(runes) > 0 {
		n := 6000
		if len(runes) < n {
			n = len(runes)
		}
		pages = append(pages, string(runes[:n]))
		runes = runes[n:]
	}
	if len(pages) == 0 {
		pages = append(pages, "")
	}
	return pages, nil
}

type evidenceReader struct {
	mu   sync.Mutex
	data map[string]any
	read map[string]map[string]map[int]bool
}

func newEvidenceReader(data map[string]any) *evidenceReader {
	return &evidenceReader{data: data, read: map[string]map[string]map[int]bool{}}
}
func (r *evidenceReader) catalog() value.Map {
	out := value.Map{}
	for kind, data := range r.data {
		p, e := evidencePages(data)
		if e != nil {
			continue
		}
		out[kind] = len(p)
	}
	return out
}
func (r *evidenceReader) tool(stage string, localPatch func(context.Context) (string, error)) agents.Tool {
	return agents.Tool{Name: "read_evidence", Description: "Read bounded evidence pages. Omit page for an index; then fetch every zero-based page of metadata, diff and feedback before completing review. local_patch reads the current local patch.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"metadata", "diff", "feedback", "local_patch"}}, "page": map[string]any{"type": "integer", "minimum": 0}}, "required": []string{"kind"}, "additionalProperties": false}, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
		var a struct {
			Kind string
			Page *int
		}
		if e := json.Unmarshal(b, &a); e != nil {
			return nil, e
		}
		data, ok := r.data[a.Kind]
		if a.Kind == "local_patch" {
			p, e := localPatch(ctx)
			if e != nil {
				return nil, e
			}
			data, ok = p, true
		}
		if !ok {
			return nil, errors.New("unknown evidence kind")
		}
		pages, e := evidencePages(data)
		if e != nil {
			return nil, e
		}
		hash := value.Hash([]byte(strings.Join(pages, "")))
		if a.Page == nil {
			return value.Map{"kind": a.Kind, "pages": len(pages), "sha256": hash, "instruction": "fetch every page with page:0 through pages-1"}, nil
		}
		if *a.Page < 0 || *a.Page >= len(pages) {
			return nil, errors.New("evidence page out of range")
		}
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.read[stage] == nil {
			r.read[stage] = map[string]map[int]bool{}
		}
		if r.read[stage][a.Kind] == nil {
			r.read[stage][a.Kind] = map[int]bool{}
		}
		r.read[stage][a.Kind][*a.Page] = true
		return value.Map{"kind": a.Kind, "page": *a.Page, "pages": len(pages), "sha256": hash, "content": pages[*a.Page]}, nil
	}}
}
func (r *evidenceReader) validate(stage string) error {
	if !strings.HasSuffix(stage, "/0") {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, kind := range []string{"metadata", "diff", "feedback"} {
		pages, e := evidencePages(r.data[kind])
		if e != nil {
			return e
		}
		for n := range pages {
			if !r.read[stage][kind][n] {
				return fmt.Errorf("review incomplete: %s page %d/%d not consumed", kind, n, len(pages))
			}
		}
	}
	return nil
}
func (r *evidenceReader) coverage() value.Map {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := value.Map{}
	for stage, kinds := range r.read {
		m := value.Map{}
		for kind, pages := range kinds {
			m[kind] = len(pages)
		}
		out[stage] = m
	}
	return out
}
