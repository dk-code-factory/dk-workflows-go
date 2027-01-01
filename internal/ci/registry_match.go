package ci

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var declaration = regexp.MustCompile(`(?s)\x60{3}dk-flaky\s*\n(.*?)\n\x60{3}`)
var negative = regexp.MustCompile(`(?i)\b(?:not|never|no|non)[ -]?(?:a )?(?:flaky|intermittent)`)
var tentative = regexp.MustCompile(`(?i)\b(?:maybe|possibly|suspect|could|might|whether|is it)\b|\?`)
var confirmed = regexp.MustCompile(`(?im)^\s*(?:confirmed flaky test|known flaky test|this test is flaky)[.: ]`)

// A partial mention is useful only as a candidate. Exact context in prose
// still needs affirmative wording or independently observed history.
func issueMatch(issue, item value.Map) string {
	text := value.String(issue["title"]) + "\n" + value.String(issue["body"])
	if len(text) > 128<<10 {
		return ""
	}
	for _, block := range declaration.FindAllStringSubmatch(text, -1) {
		d, err := value.Object([]byte(block[1]))
		if err == nil && value.Equal(identity(d), identity(item)) {
			if d["flaky"] == true {
				return "explicit"
			}
			return "matching"
		}
	}
	for _, raw := range identity(item) {
		if !value.Text(raw) || !strings.Contains(text, "\x60"+value.String(raw)+"\x60") {
			if value.Text(item["test"]) && value.Text(item["signature"]) && strings.Contains(text, value.String(item["test"])) && strings.Contains(text, value.String(item["signature"])) {
				return "candidate"
			}
			return ""
		}
	}
	if negative.MatchString(text) {
		return ""
	}
	if !tentative.MatchString(text) && confirmed.MatchString(text) {
		return "explicit"
	}
	return "matching"
}

func historicalProof(ctx context.Context, repo string, rows []any, item value.Map) (value.Map, error) {
	failures := []value.Map{}
	passes := map[string][]value.Map{}
	for _, raw := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := value.Obj(raw)
		if row["complete"] != true || !validObservation(repo, row) || row["workflow"] != item["workflow"] || row["job"] != item["job"] || row["test"] != item["test"] {
			continue
		}
		head := value.String(row["head"])
		if row["outcome"] == "fail" && row["signature"] == item["signature"] {
			failures = append(failures, row)
		}
		if row["outcome"] == "pass" {
			passes[head] = append(passes[head], row)
		}
	}
	for _, failure := range failures {
		failed, err := time.Parse(time.RFC3339Nano, value.String(failure["completed_at"]))
		if err != nil {
			continue
		}
		for _, pass := range passes[value.String(failure["head"])] {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			when, err := time.Parse(time.RFC3339Nano, value.String(pass["completed_at"]))
			if err != nil || !when.After(failed) {
				continue
			}
			if value.Int(pass["run_id"]) == value.Int(failure["run_id"]) && value.Int(pass["attempt"]) == value.Int(failure["attempt"]) && value.Int(pass["job_id"]) == value.Int(failure["job_id"]) {
				continue
			}
			return value.Map{"kind": "same_commit_fail_pass", "failure": failure, "pass": pass}, nil
		}
	}
	return nil, nil
}
