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
	longFence       = regexp.MustCompile("`{4,}|~{4,}")
	protectedCode   = regexp.MustCompile("(?ims)^[ \\t]{0,3}(?:>[ \\t]?)?(?:```[^\n]*\n.*?^[ \\t]{0,3}(?:>[ \\t]?)?```[ \\t]*$|~~~[^\n]*\n.*?^[ \\t]{0,3}(?:>[ \\t]?)?~~~[ \\t]*$)|" + rawCodePattern() + "|``[^`]*``|`[^`]+`|^(?: {4}| *\\t)[^\n]*(?:\n|$)")
)

func rawCodePattern() string {
	var patterns []string
	for _, tag := range []string{"pre", "code", "script", "style", "textarea", "xmp"} {
		patterns = append(patterns, "<"+tag+`\b(?:[^"'<>]|"[^"]*"|'[^']*')*>.*?</`+tag+">")
	}
	return strings.Join(patterns, "|")
}

// Keep typed code fragments separate from prose. A literal placeholder in
// an author's text must never compare equal to protected source code.
func canonicalFinding(body string) string {
	outside := html.UnescapeString(protectedCode.ReplaceAllString(body, ""))
	if longFence.MatchString(body) || uncertainCode.MatchString(outside) || strings.ContainsAny(outside, "'\"\\") {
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
	for _, span := range protectedCode.FindAllStringIndex(body, -1) {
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
	masked := []byte(body)
	for _, span := range protectedCode.FindAllStringIndex(body, -1) {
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
	if longFence.MatchString(body) || uncertainCode.MatchString(html.UnescapeString(protectedCode.ReplaceAllString(body, ""))) {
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
