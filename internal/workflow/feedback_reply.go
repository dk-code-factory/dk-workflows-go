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
	_, err := feedbackQuotes(body, answer)
	return err
}

func feedbackQuotes(body, answer string) ([]string, error) {
	var excerpts []string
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
			return nil, errors.New("quote original feedback before each answer")
		}
		excerpts = append(excerpts, excerpt)
		start := i
		for i < len(lines) && !strings.HasPrefix(lines[i], ">") {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "Reply to [comment](") {
				return nil, errors.New("source headings are controller-owned")
			}
			i++
		}
		if !value.Text(strings.Join(lines[start:i], "\n")) {
			return nil, errors.New("missing answer after feedback quote")
		}
	}
	return excerpts, nil
}

// feedbackResolution rechecks the original disposition before publication.
// One open peer request prevents resolution even within a single comment.
func feedbackResolution(policy, item, report value.Map) (bool, error) {
	if item["kind"] != "reply-inline" || report["disposition"] != "answered" && report["disposition"] != "non_actionable" {
		return false, nil
	}
	resolve := policy["resolve_thread"] == true
	if _, versioned := policy["request_contract"]; !versioned && report["requests"] == nil {
		return resolve, nil
	}
	if !value.Equal(policy["request_contract"], 1) {
		return false, errors.New("unsupported feedback request contract")
	}
	body := strings.ReplaceAll(value.String(item["body"]), "\r\n", "\n")
	quotes, err := feedbackQuotes(body, value.String(report["answer"]))
	if err != nil {
		return false, err
	}
	remaining := body
	answered := 0
	for _, raw := range value.List(report["requests"]) {
		row := value.Obj(raw)
		excerpt := value.String(row["excerpt"])
		_, rest, found := strings.Cut(remaining, excerpt)
		if !found || !value.Text(excerpt) || !value.Text(row["reason"]) {
			return false, errors.New("ordered source excerpts and participant reasons required")
		}
		remaining = rest
		switch row["participant"] {
		case "author":
			if answered >= len(quotes) || quotes[answered] != excerpt {
				return false, errors.New("each author request needs its own matching answer")
			}
			answered++
		case "peer":
			resolve = false
		default:
			return false, errors.New("unknown feedback participant")
		}
	}
	if answered == 0 || answered != len(quotes) {
		return false, errors.New("unexpected answer or missing author obligation")
	}
	return resolve, nil
}
