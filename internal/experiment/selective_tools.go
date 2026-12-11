package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// sourceSpan uses zero-based, half-open offsets internally. Tool-facing ranges
// use one-based inclusive line numbers, matching search results and diffs.
type sourceSpan struct{ start, end int }

func mergeSpans(spans []sourceSpan) []sourceSpan {
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	out := []sourceSpan{}
	for _, s := range spans {
		if len(out) > 0 && s.start <= out[len(out)-1].end {
			if s.end > out[len(out)-1].end {
				out[len(out)-1].end = s.end
			}
		} else {
			out = append(out, s)
		}
	}
	return out
}

func sourceLines(ctx context.Context, root, name string) ([]string, string, error) {
	if e := ctx.Err(); e != nil {
		return nil, "", e
	}
	p, e := sourcePath(root, name)
	if e != nil {
		return nil, "", e
	}
	data, e := os.ReadFile(p)
	if e != nil {
		return nil, "", e
	}
	if len(data) > 8<<20 {
		return nil, "", errors.New("source grew beyond file size limit")
	}
	return strings.Split(string(data), "\n"), value.Hash(data), ctx.Err()
}

func spanResults(lines []string, spans []sourceSpan) []any {
	out := []any{}
	for _, span := range spans {
		out = append(out, value.Map{"start_line": span.start + 1, "end_line": span.end, "lines": lines[span.start:span.end]})
	}
	return out
}

func boundedRegions(lines []string, spans []sourceSpan) ([]any, error) {
	// An individual source line may be enormous even when the line count is
	// bounded. Never return a partial line without making the omission explicit.
	bytes := 0
	for _, s := range spans {
		for _, line := range lines[s.start:s.end] {
			bytes += len(line) + 1
			if bytes > 128<<10 {
				return nil, errors.New("selected source exceeds 128 KiB; request smaller ranges or fewer matches/context lines")
			}
		}
	}
	return spanResults(lines, spans), nil
}

const maxSearchContext = 100

// selectiveSearchTool preserves every selected match and its exact context,
// returning overlapping context once. Pagination exposes every additional hit.
func selectiveSearchTool(root string) agents.Tool {
	return agents.Tool{Name: "search_file", Description: "Find a literal substring in one source file. Returns one-based match line, context_start and exact lines; context already returned for an earlier match is omitted. Bounds: context=0..100 (default2), match_limit=1..30 (default30), match_offset>=0 (default0). More hits set truncated=true and next_match_offset; use match_offset to read them. Source response bound:128 KiB; excess fails explicitly, so use fewer matches or less context.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"path": map[string]any{"type": "string"}, "query": map[string]any{"type": "string", "minLength": 1},
		"context":      map[string]any{"type": "integer", "minimum": 0, "maximum": maxSearchContext},
		"match_offset": map[string]any{"type": "integer", "minimum": 0},
		"match_limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 30},
	}, "required": []string{"path", "query"}, "additionalProperties": false}, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
		var a struct {
			Path, Query string
			Context     *int
			Offset      int  `json:"match_offset"`
			Limit       *int `json:"match_limit"`
		}
		if e := json.Unmarshal(b, &a); e != nil {
			return nil, e
		}
		contextLines, limit := 2, 30
		if a.Context != nil {
			contextLines = *a.Context
		}
		if a.Limit != nil {
			limit = *a.Limit
		}
		if a.Query == "" || a.Offset < 0 || contextLines < 0 || contextLines > maxSearchContext || limit < 1 || limit > 30 {
			return nil, errors.New("invalid search bounds")
		}
		lines, _, e := sourceLines(ctx, root, a.Path)
		if e != nil {
			return nil, e
		}
		total := 0
		matches := []any{}
		lastEnd, outputBytes := 0, 0
		for n, line := range lines {
			if e := ctx.Err(); e != nil {
				return nil, e
			}
			if !strings.Contains(line, a.Query) {
				continue
			}
			if total >= a.Offset && len(matches) < limit {
				start, end := n-contextLines, n+contextLines+1
				if start < 0 {
					start = 0
				}
				if end > len(lines) {
					end = len(lines)
				}
				if start < lastEnd {
					start = lastEnd
				}
				match := value.Map{"line": n + 1}
				if start < end {
					for _, text := range lines[start:end] {
						outputBytes += len(text) + 1
					}
					if outputBytes > 128<<10 {
						return nil, errors.New("selected source exceeds 128 KiB; request fewer matches/context lines")
					}
					match["context_start"] = start + 1
					match["lines"] = lines[start:end]
					lastEnd = end
				}
				matches = append(matches, match)
			}
			total++
		}
		if a.Offset > total {
			return nil, errors.New("match_offset exceeds total matches")
		}
		next := a.Offset + len(matches)
		out := value.Map{"matches": matches, "total_matches": total}
		if next < total {
			out["truncated"] = true
			out["next_match_offset"] = next
		}
		return out, ctx.Err()
	}}
}

func readRangesTool(root string) agents.Tool {
	integer := map[string]any{"type": "integer", "minimum": 1}
	rangeSchema := map[string]any{"type": "object", "properties": map[string]any{"start_line": integer, "end_line": integer}, "required": []string{"start_line", "end_line"}, "additionalProperties": false}
	return agents.Tool{Name: "read_ranges", Description: "Read up to 16 exact source ranges in one file/call using one-based inclusive start_line/end_line. Overlapping/adjacent ranges are merged. At most 1000 unique lines and128 KiB; invalid/out-of-file ranges or excess output fail explicitly. Use search_file line numbers for focused reads; read_file remains available.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"path": map[string]any{"type": "string"}, "ranges": map[string]any{"type": "array", "minItems": 1, "maxItems": 16, "items": rangeSchema},
	}, "required": []string{"path", "ranges"}, "additionalProperties": false}, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
		var a struct {
			Path   string
			Ranges []struct {
				Start int `json:"start_line"`
				End   int `json:"end_line"`
			}
		}
		if e := json.Unmarshal(b, &a); e != nil {
			return nil, e
		}
		if len(a.Ranges) == 0 || len(a.Ranges) > 16 {
			return nil, errors.New("require 1 through 16 ranges")
		}
		lines, sha, e := sourceLines(ctx, root, a.Path)
		if e != nil {
			return nil, e
		}
		spans := []sourceSpan{}
		for _, r := range a.Ranges {
			if r.Start < 1 || r.End < r.Start || r.End > len(lines) {
				return nil, errors.New("range is outside source lines")
			}
			spans = append(spans, sourceSpan{r.Start - 1, r.End})
		}
		spans = mergeSpans(spans)
		total := 0
		for _, s := range spans {
			total += s.end - s.start
		}
		if total > 1000 {
			return nil, errors.New("ranges exceed 1000 unique lines; select smaller ranges")
		}
		regions, e := boundedRegions(lines, spans)
		if e != nil {
			return nil, e
		}
		return value.Map{"path": a.Path, "sha256": sha, "total_lines": len(lines), "regions": regions}, ctx.Err()
	}}
}
