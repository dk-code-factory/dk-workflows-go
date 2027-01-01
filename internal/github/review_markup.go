package github

import (
	"html"
	"io"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	tokenizer "golang.org/x/net/html"
)

var (
	qodoID          = regexp.MustCompile(`https://[\w.-]+\.qodo\.ai/findings/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})\b`)
	numberedSummary = regexp.MustCompile(`(?i)^(<details\b[^>]*>\s*<summary\b[^>]*>)\s*\d+[.)]\s*`)
	qodoBadge       = regexp.MustCompile(`\s*<code>\s*(?:🐞 Bug|🔗 Cross-repo conflict)\s*</code>(?:\s*<code>\s*(?:⭐ New|👈 Shift left)\s*</code>)?\s*$`)
	uncertainCode   = regexp.MustCompile("(?im)[`~\\t\\\\]|</?(?:pre|code|script|style|textarea|xmp|plaintext)\\b|^[ \\t]{0,3}(?:>[ \\t]?)+(?:[ \\t]{2,}|\\t)|^[ \\t]*(?:[-+*]|[0-9]+[.)])(?:[ \\t]{2,}|\\t)")
	proseTags       = regexp.MustCompile(`(?i)</?(?:details|summary|br|hr|b|i|strong|ins)\b[^>]*>`)
	quotePrefix     = regexp.MustCompile(`(?m)^[ \t]*>[ \t]?`)
	emphasis        = regexp.MustCompile(`\*\*([^\s*](?:[^*\n]*?[^\s*])?)\*\*`)
	tickRun         = regexp.MustCompile("`+")
	fenceLine       = regexp.MustCompile("^[ \\t]{0,3}(?:>[ \\t]?)?(`{3,}|~{3,})")
	indentLine      = regexp.MustCompile(`^(?: {4}| *\t)`)
	inlineStart     = regexp.MustCompile("(?i)`+|<(?:pre|code|script|style|textarea|xmp)\\b")
	rawCode         = regexp.MustCompile("(?is)^(?:" + rawCodePattern() + ")")
	structureEnd    = regexp.MustCompile(`(?i)^</(?:summary|details|blockquote)\s*>$`)
)

func rawCodePattern() string {
	var patterns []string
	for _, tag := range []string{"pre", "code", "script", "style", "textarea", "xmp"} {
		patterns = append(patterns, "<"+tag+`\b(?:[^"'<>]|"[^"]*"|'[^']*')*>.*?</`+tag+">")
	}
	return strings.Join(patterns, "|")
}

// Scan in source order. A fence consumes whole lines, while an inline
// delimiter must be paired with an entire run of the same width. Stop
// on an unmatched opener so later HTML cannot become report metadata.
func findingCode(body string) ([][2]int, string, bool) {
	var spans [][2]int
	var outside strings.Builder
	last, next := 0, 0
	for pos := 0; pos < len(body); {
		begin, end := pos, 0
		if pos >= next {
			_, more, _ := strings.Cut(body[pos:], "\n")
			next = len(body) - len(more)
		}
		line := strings.TrimSuffix(body[pos:next], "\n")
		if pos == 0 || body[pos-1] == '\n' {
			if m := fenceLine.FindStringSubmatch(line); m != nil {
				for cursor := next; cursor < len(body); {
					closeLine, tail, _ := strings.Cut(body[cursor:], "\n")
					if closeMatch := fenceLine.FindStringSubmatch(closeLine); closeMatch != nil && closeMatch[1] == m[1] && strings.Trim(closeLine[len(closeMatch[0]):], " \t") == "" {
						end = cursor + len(closeLine)
						break
					}
					cursor = len(body) - len(tail)
				}
				if end == 0 {
					return nil, "", false
				}
			} else if indentLine.MatchString(line) {
				end = next
			}
		}
		if end == 0 {
			match := inlineStart.FindStringIndex(line)
			if match == nil {
				pos = next
				continue
			}
			begin = pos + match[0]
			if body[begin] == '<' {
				if raw := rawCode.FindStringIndex(body[begin:]); raw != nil {
					end = begin + raw[1]
				}
			} else {
				for cursor := pos + match[1]; cursor < len(body); {
					run := tickRun.FindStringIndex(body[cursor:])
					if run == nil {
						break
					}
					cursor += run[1]
					if run[1]-run[0] == match[1]-match[0] {
						end = cursor
						break
					}
				}
			}
			if end == 0 {
				return nil, "", false
			}
		}
		outside.WriteString(body[last:begin])
		spans = append(spans, [2]int{begin, end})
		last, pos = end, end
	}
	outside.WriteString(body[last:])
	return spans, html.UnescapeString(outside.String()), true
}

// Keep typed code fragments separate from prose. A literal placeholder in
// an author's text must never compare equal to protected source code.
func canonicalFinding(body string) string {
	spans, outside, ok := findingCode(body)
	if !ok || uncertainCode.MatchString(outside) || strings.ContainsAny(outside, "'\"\\") {
		return value.MustDigest([]string{"verbatim", body})
	}
	parts := [][2]string{}
	prose := func(s string) {
		s = quotePrefix.ReplaceAllString(proseTags.ReplaceAllString(s, ""), "")
		if !strings.Contains(s, "***") {
			s = emphasis.ReplaceAllString(s, "$1")
		}
		s = strings.Join(strings.Fields(html.UnescapeString(s)), " ")
		if s != "" {
			parts = append(parts, [2]string{"prose", s})
		}
	}
	start := 0
	for _, span := range spans {
		prose(body[start:span[0]])
		parts = append(parts, [2]string{"code", body[span[0]:span[1]]})
		start = span[1]
	}
	prose(body[start:])
	return value.MustDigest(parts)
}

type findingTag struct {
	name       string
	closing    bool
	begin, end int
}

// Mask Markdown and raw code without moving any byte offset used for
// slicing the original report. Parse tags with a real HTML tokenizer.
func findingMarkup(body string) ([]findingTag, map[int]bool, bool) {
	spans, _, ok := findingCode(body)
	if !ok {
		return nil, nil, false
	}
	masked := []byte(body)
	for _, span := range spans {
		for i := span[0]; i < span[1]; i++ {
			if masked[i] != '\n' {
				masked[i] = ' '
			}
		}
	}
	parser := tokenizer.NewTokenizer(strings.NewReader(string(masked)))
	var tags []findingTag
	comments := map[int]bool{}
	depth, pos := 0, 0
	for {
		kind := parser.Next()
		if kind == tokenizer.ErrorToken {
			return tags, comments, parser.Err() == io.EOF && depth == 0
		}
		raw := string(parser.Raw())
		begin := pos
		pos += len(raw)
		switch kind {
		case tokenizer.CommentToken:
			if !strings.HasPrefix(raw, "<!--") || !strings.HasSuffix(raw, "-->") {
				return nil, nil, false
			}
			if depth == 0 {
				comments[begin] = true
			}
		case tokenizer.DoctypeToken:
			return nil, nil, false
		case tokenizer.StartTagToken, tokenizer.EndTagToken, tokenizer.SelfClosingTagToken:
			name, _ := parser.TagName()
			tag := strings.ToLower(string(name))
			closing := kind == tokenizer.EndTagToken
			if closing && (tag == "summary" || tag == "details" || tag == "blockquote") && !structureEnd.MatchString(raw) {
				return nil, nil, false
			}
			switch tag {
			case "blockquote":
				if kind == tokenizer.SelfClosingTagToken {
					return nil, nil, false
				}
				if closing {
					depth--
				} else {
					depth++
				}
				if depth < 0 {
					return nil, nil, false
				}
			case "details", "summary":
				if kind == tokenizer.SelfClosingTagToken {
					return nil, nil, false
				}
				if depth == 0 {
					tags = append(tags, findingTag{tag, closing, begin, pos})
				}
			case "code", "pre", "script", "style", "textarea", "xmp", "plaintext":
				return nil, nil, false
			}
		}
	}
}

func findingIDs(body string) map[string]string {
	ids := map[string]string{}
	for _, m := range qodoID.FindAllStringSubmatch(body, -1) {
		ids["qodo:"+m[1]] = ""
	}
	return ids
}

func qodoFindings(body string) (map[string]string, bool) {
	found := map[string]string{}
	if !strings.Contains(body, "Code Review by Qodo") {
		return found, true
	}
	ids := findingIDs(body)
	_, outside, valid := findingCode(body)
	if !valid || uncertainCode.MatchString(outside) {
		return ids, false
	}
	tags, _, ok := findingMarkup(body)
	if !ok {
		return ids, false
	}
	var stack []int
	for i, tag := range tags {
		if tag.name != "details" {
			continue
		}
		if !tag.closing {
			stack = append(stack, i)
			continue
		}
		if len(stack) == 0 {
			return ids, false
		}
		start := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		block := body[tags[start].begin:tag.end]
		if !numberedSummary.MatchString(block) {
			continue
		}
		if start+2 >= i || tags[start+1].name != "summary" || tags[start+1].closing || tags[start+2].name != "summary" || !tags[start+2].closing {
			return ids, false
		}
		keys := findingIDs(block)
		if len(keys) != 1 {
			return ids, false
		}
		for key := range keys {
			if _, duplicate := found[key]; duplicate {
				return ids, false
			}
			header := body[tags[start].begin:tags[start+2].begin]
			header = qodoBadge.ReplaceAllString(numberedSummary.ReplaceAllString(header, "$1"), "")
			found[key] = canonicalFinding(header + body[tags[start+2].begin:tag.end])
		}
	}
	if len(stack) > 0 || len(found) != len(ids) {
		return ids, false
	}
	return found, true
}
