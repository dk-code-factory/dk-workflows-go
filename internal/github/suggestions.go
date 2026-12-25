package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Suggestion keeps the original inline comment as the identity of the work.
// Prose recommendations need semantic assessment; they are never parsed as code.
type Suggestion struct {
	ID          int     `json:"id"`
	URL         string  `json:"url"`
	Author      string  `json:"author"`
	Body        string  `json:"body"`
	Updated     string  `json:"updated_at"`
	Path        string  `json:"path"`
	Commit      string  `json:"commit"`
	Side        string  `json:"side"`
	StartSide   string  `json:"start_side,omitempty"`
	Line        int     `json:"line"`
	StartLine   int     `json:"start_line"`
	Replacement *string `json:"replacement,omitempty"`
}

var suggestionCommit = regexp.MustCompile(`^[a-f0-9]{40}$`)

func suggestion(raw value.Map, p Pull) (Suggestion, error) {
	s := Suggestion{ID: value.Int(raw["id"]), URL: value.String(raw["html_url"]), Author: value.String(value.Obj(raw["user"])["login"]), Body: value.String(raw["body"]), Updated: value.String(raw["updated_at"]), Path: value.String(raw["path"]), Commit: value.String(raw["commit_id"]), Side: value.String(raw["side"]), Line: value.Int(raw["line"]), StartLine: value.Int(raw["start_line"]), StartSide: value.String(raw["start_side"])}
	u, err := url.Parse(s.URL)
	parent := "https://" + p.Host + "/api/v3/repos/" + p.Repository + "/pulls/" + strconv.Itoa(p.Number)
	if p.Host == "github.com" {
		parent = "https://api.github.com/repos/" + p.Repository + "/pulls/" + strconv.Itoa(p.Number)
	}
	if err != nil || s.ID <= 0 || !value.Equal(raw["id"], s.ID) || !strings.EqualFold(value.String(raw["pull_request_url"]), parent) || u.Scheme != "https" || u.Host != p.Host || u.User != nil || u.RawPath != "" || !strings.EqualFold(u.Path, "/"+p.Repository+"/pull/"+strconv.Itoa(p.Number)) || u.RawQuery != "" || u.Fragment != "discussion_r"+strconv.Itoa(s.ID) || !value.Text(s.Author) || !value.Text(s.Body) || !value.Text(s.Updated) || !suggestionCommit.MatchString(s.Commit) || !SafeSuggestionPath(s.Path) {
		return Suggestion{}, errors.New("incomplete or conflicting suggestion comment identity")
	}
	if raw["in_reply_to_id"] != nil {
		return Suggestion{}, errors.New("select the original suggestion comment, not a reply")
	}
	if s.StartLine == 0 {
		s.StartLine = s.Line
	}
	s.Replacement, _ = SuggestionReplacement(s.Body)
	if s.Side != "RIGHT" || (raw["start_line"] != nil || s.StartSide != "") && s.StartSide != "RIGHT" {
		s.Replacement = nil
	}
	return s, nil
}

func SafeSuggestionPath(p string) bool {
	if p == "" || path.Clean(p) != p || strings.HasPrefix(p, "/") || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "\\\x00\r\n") {
		return false
	}
	components := strings.Split(p, "/")
	if len(components) > 256 {
		return false
	}
	for _, component := range components {
		if strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}

func FetchSuggestion(ctx context.Context, api API, p Pull, id int) (Suggestion, error) {
	if id <= 0 {
		return Suggestion{}, errors.New("positive original suggestion comment ID required")
	}
	raw, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/comments/%d", p.Repository, id), nil)
	if err != nil {
		return Suggestion{}, err
	}
	s, err := suggestion(value.Obj(raw), p)
	if err == nil && s.ID != id {
		return Suggestion{}, errors.New("suggestion comment ID changed")
	}
	return s, err
}

// Suggestions exposes native blocks and Code Quality prose in feedback reads.
// Individual prose comments by other authors can also be selected by ID.
func Suggestions(inline []any, p Pull) ([]Suggestion, error) {
	result := []Suggestion{}
	for _, item := range inline {
		raw := value.Obj(item)
		if raw["in_reply_to_id"] != nil {
			continue
		}
		_, native := SuggestionReplacement(value.String(raw["body"]))
		if !native && value.Obj(raw["user"])["login"] != "github-code-quality[bot]" {
			continue
		}
		s, err := suggestion(raw, p)
		if err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, nil
}

// SuggestionReplacement recognizes one unambiguous, un-offset fenced block.
// Other fences, multiple suggestions and range offsets require explicit edits.
func SuggestionReplacement(body string) (*string, bool) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	fence := ""
	active, count := false, 0
	var content []string
	var result *string
	for _, line := range lines {
		trim := strings.TrimLeft(line, " ")
		if len(line)-len(trim) > 3 {
			trim = line
		}
		if fence != "" {
			closing := strings.TrimRight(trim, " \t")
			if len(closing) >= len(fence) && strings.Trim(closing, fence[:1]) == "" {
				if active {
					replacement := strings.Join(content, "\n")
					result = &replacement
				}
				fence, active = "", false
			} else if active {
				content = append(content, line)
			}
			continue
		}
		if len(trim) < 3 || (trim[0] != '`' && trim[0] != '~') {
			continue
		}
		n := 0
		for n < len(trim) && trim[n] == trim[0] {
			n++
		}
		if n < 3 || trim[0] == '`' && strings.ContainsRune(trim[n:], '`') {
			continue
		}
		fence = trim[:n]
		info := strings.TrimSpace(trim[n:])
		if strings.HasPrefix(info, "suggestion") {
			count++
			if info != "suggestion" {
				return nil, true
			}
			active, content = true, nil
		}
	}
	if count != 1 || active {
		return nil, count > 0
	}
	return result, true
}
