package decisions

import (
	"bytes"
	"errors"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// Section offsets index the original UTF-8 bytes, including indentation and
// line endings. End is the start of the next heading of equal or lesser depth.
type Section struct {
	Title                      string
	Level, Start, Content, End int
}

// Sections examines document-level headings only. A probe heading after a
// blank line must remain visible. Otherwise appending a decision could silently
// place it inside an unterminated code example or raw HTML block.
func Sections(body string) ([]Section, error) {
	source := []byte(body + "\n\n## end-of-record\n")
	for i := 0; i < len(body); i++ {
		if source[i] == '\r' && (i+1 == len(body) || source[i+1] != '\n') {
			source[i] = '\n'
		}
	}
	doc := goldmark.DefaultParser().Parse(text.NewReader(source))
	var sections []Section
	var stack []int
	for node := doc.FirstChild(); node != nil; node = node.NextSibling() {
		h, ok := node.(*ast.Heading)
		if !ok {
			continue
		}
		pos := h.Pos()
		if pos == len(body)+2 {
			return sections, nil
		}
		if pos < 0 || pos >= len(body) {
			return nil, errors.New("unexpected Markdown heading position")
		}
		first := pos
		title := ""
		if h.Lines().Len() != 0 {
			first = h.Lines().At(0).Start
			title = strings.TrimSpace(string(h.Lines().Value(source)))
		}
		start := bytes.LastIndexByte(source[:first], '\n') + 1
		// Setext lines exclude the underline. Locate it after the final
		// title line. For ATX headings the marker precedes the title segment.
		if h.Lines().Len() > 0 && !bytes.HasPrefix(bytes.TrimSpace(source[start:first]), []byte("#")) {
			last := h.Lines().At(h.Lines().Len() - 1).Start
			if n := bytes.IndexByte(source[last:len(body)], '\n'); n >= 0 {
				pos = last + n + 1
			}
		}
		content := len(body)
		if n := bytes.IndexByte(source[pos:len(body)], '\n'); n >= 0 {
			content = pos + n + 1
		}
		for len(stack) > 0 {
			i := stack[len(stack)-1]
			if sections[i].Level < h.Level {
				break
			}
			sections[i].End = start
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, len(sections))
		sections = append(sections, Section{Title: title, Level: h.Level, Start: start, Content: content, End: len(body)})
	}
	return nil, errors.New("unclosed Markdown example prevents a bounded decision edit")
}

// DecisionSection accepts one unambiguous configured heading. A nil section
// means that the document can safely receive a new section.
func DecisionSection(body, heading string) (*Section, error) {
	title := strings.TrimSpace(heading)
	if title == "" || strings.ContainsAny(heading, "#\r\n\x00") {
		return nil, errors.New("invalid decision heading")
	}
	sections, err := Sections(body)
	if err != nil {
		return nil, err
	}
	var match *Section
	for i, s := range sections {
		if strings.EqualFold(s.Title, title) {
			if match != nil {
				return nil, errors.New("ambiguous decision heading")
			}
			match = &sections[i]
		}
	}
	return match, nil
}
