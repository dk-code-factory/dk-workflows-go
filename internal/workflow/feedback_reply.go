package workflow

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var feedbackLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(?:\[bot\])?$`)

// The assessor and verifier own the bundled quote/answer text. Only the
// controller may supply the source heading and choose the routing parent.
func renderFeedbackReply(pr string, item value.Map, answer string) (value.Map, string, error) {
	id := value.Int(item["source_id"])
	url := value.String(item["url"])
	login := value.String(value.Obj(item["author"])["login"])
	if id <= 0 || !feedbackLogin.MatchString(login) || !value.Text(pr) {
		return nil, "", errors.New("missing original feedback identity")
	}
	kind, fragment := "issue_comment", "issuecomment-"
	record := value.Map{"id": id, "url": url, "author": login}
	heading := ""
	switch item["kind"] {
	case "reply-inline":
		kind, fragment = "inline_comment", "discussion_r"
		if !value.Text(item["thread"]) || value.Int(item["parent"]) <= 0 {
			return nil, "", errors.New("inline reply requires original thread and parent")
		}
		record["thread_id"] = item["thread"]
	case "reply-comment":
		if strings.HasPrefix(value.String(item["id"]), "reviews:") {
			kind, fragment = "review", "pullrequestreview-"
		}
		heading = fmt.Sprintf("Reply to [comment](%s) from @%s:\n\n", url, login)
	default:
		return nil, "", errors.New("unsupported reply destination")
	}
	if url != fmt.Sprintf("%s#%s%d", pr, fragment, id) {
		return nil, "", errors.New("feedback source URL disagrees with original identity")
	}
	if err := validateFeedbackPairs(value.String(item["body"]), answer); err != nil {
		return nil, "", err
	}
	record["kind"] = kind
	return record, heading + answer, nil
}

func validateFeedbackPairs(body, answer string) error {
	lines := strings.Split(answer, "\n")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	for i := 0; i < len(lines); {
		var quote []string
		for i < len(lines) && strings.HasPrefix(lines[i], ">") {
			quote = append(quote, strings.TrimPrefix(lines[i][1:], " "))
			i++
		}
		excerpt := strings.Join(quote, "\n")
		if !value.Text(excerpt) || !strings.Contains(body, excerpt) || i == len(lines) || lines[i] != "" {
			return errors.New("quote original feedback before each answer")
		}
		start := i
		for i < len(lines) && !strings.HasPrefix(lines[i], ">") {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "Reply to [comment](") {
				return errors.New("source headings are controller-owned")
			}
			i++
		}
		if !value.Text(strings.Join(lines[start:i], "\n")) {
			return errors.New("missing answer after feedback quote")
		}
	}
	return nil
}
