package ci

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func issueNumber(repo, url string) (int, error) {
	base := "https://" + repo + "/issues/"
	n, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(url), base))
	if err != nil || n <= 0 || !strings.EqualFold(url, base+strconv.Itoa(n)) {
		return 0, errors.New("foreign or ambiguous issue URL")
	}
	return n, nil
}

func issueEvent(ctx context.Context, repo string, rows []any, item, issue value.Map) (value.Map, error) {
	event := value.Map{"status": "unavailable", "issue_state": "unavailable", "issue_updated_at": nil, "issue_evidence": nil, "proof": nil}
	if issue == nil {
		return event, nil
	}
	event["issue_state"], event["issue_updated_at"], event["issue_evidence"] = issue["state"], issue["updated_at"], registryDigest(issue)
	event["status"] = "candidate"
	switch issueMatch(issue, item) {
	case "explicit":
		event["proof"] = value.Map{"kind": "explicit_issue", "url": item["issue_url"]}
	case "matching":
		proof, err := historicalProof(ctx, repo, rows, item)
		if err != nil {
			return nil, err
		}
		if proof != nil {
			event["proof"] = proof
		}
	}
	if issue["state"] == "closed" {
		event["status"] = "closed"
	} else if issue["state"] == "open" && event["proof"] != nil {
		event["status"] = "active"
	}
	return event, nil
}

// Synchronize rereads linked issues even when a search found nothing. Never
// hold the shared registry lock across a GitHub request.
func (r Registry) Synchronize(ctx context.Context, api github.API, numbers []int, targets []value.Map) (value.Map, error) {
	data, err := r.Load()
	if err != nil {
		return nil, err
	}
	var selected map[string]bool
	if targets != nil {
		selected = map[string]bool{}
		for _, target := range targets {
			for _, field := range identity(target) {
				if !value.Text(field) {
					return nil, errors.New("complete test identity required")
				}
			}
			selected[value.MustDigest(identity(target))] = true
		}
	}
	links := map[string]bool{}
	for _, entry := range sortedEntries(data, selected) {
		link := value.String(value.Obj(entry)["issue_url"])
		if _, err := issueNumber(r.Repository, link); err != nil {
			return nil, err
		}
		links[link] = true
	}
	for _, n := range numbers {
		if n < 1 {
			return nil, errors.New("positive issue numbers required")
		}
		links[fmt.Sprintf("https://%s/issues/%d", r.Repository, n)] = true
	}
	urls := []string{}
	for link := range links {
		urls = append(urls, link)
	}
	slices.Sort(urls)
	live := map[string]value.Map{}
	unavailable := []any{}
	failures := value.Map{}
	_, repo, _ := strings.Cut(r.Repository, "/")
	for _, link := range urls {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, _ := issueNumber(r.Repository, link)
		raw, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/issues/%d", repo, n), nil)
		issue := value.Obj(raw)
		if err != nil || !value.Equal(issue["number"], n) || !strings.EqualFold(value.String(issue["html_url"]), link) || issue["pull_request"] != nil || issue["state"] != "open" && issue["state"] != "closed" || !value.Text(issue["updated_at"]) {
			unavailable = append(unavailable, link)
			failures[link] = "issue unavailable or identity changed"
			if errors.Is(err, context.DeadlineExceeded) {
				failures[link] = "issue request timed out"
			}
			if partial, _ := ctx.Value(diagnosticsKey{}).(value.Map); partial != nil {
				known := value.Obj(partial["issue_errors"])
				if known == nil {
					known = value.Map{}
					partial["issue_errors"] = known
				}
				known[link] = failures[link]
			}
			continue
		}
		live[link] = issue
	}
	checked := time.Now().UTC().Format(time.RFC3339Nano)
	var entries []any
	err = r.update(ctx, func(current value.Map) error {
		if !value.Equal(current["entries"], data["entries"]) {
			return errors.New("flake links changed during synchronization, refresh")
		}
		for _, key := range []string{"issue_snapshots", "issue_failures"} {
			if current[key] == nil {
				current[key] = value.Map{}
			}
		}
		records := value.Obj(current["entries"])
		snapshots := value.Obj(current["issue_snapshots"])
		problems := value.Obj(current["issue_failures"])
		for link, reason := range failures {
			history := value.List(problems[link])
			if len(history) == 0 || value.Obj(history[len(history)-1])["error"] != reason {
				problems[link] = append(history, value.Map{"checked_at": checked, "error": reason})
			}
		}
		rows := value.List(current["observations"])
		candidates := map[string]value.Map{}
		for _, raw := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			row := value.Obj(raw)
			if row["outcome"] != "fail" || row["complete"] != true || !validObservation(r.Repository, row) {
				continue
			}
			key := value.MustDigest(identity(row))
			if selected == nil || selected[key] {
				candidates[key] = row
			}
		}
		for link, issue := range live {
			snapshots[registryDigest(issue)] = issue
			for _, item := range candidates {
				if err := ctx.Err(); err != nil {
					return err
				}
				if issueMatch(issue, item) == "" {
					continue
				}
				key := registryDigest([]any{identity(item), link})
				if records[key] == nil {
					records[key] = value.Map{"workflow": item["workflow"], "job": item["job"], "test": item["test"], "signature": item["signature"], "issue_url": link}
				}
			}
		}
		entries = sortedEntries(current, selected)
		for _, raw := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			entry := value.Obj(raw)
			link := value.String(entry["issue_url"])
			event, err := issueEvent(ctx, r.Repository, rows, entry, live[link])
			if err != nil {
				return err
			}
			history := value.List(entry["history"])
			changed := len(history) == 0
			for k, v := range event {
				if !changed && !value.Equal(value.Obj(history[len(history)-1])[k], v) {
					changed = true
				}
				entry[k] = v
			}
			if changed {
				entry["history"] = append(history, value.Merge(event, value.Map{"at": checked}))
			}
			entry["active"], entry["checked_at"] = event["status"] == "active", checked
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return value.Map{"checked_at": checked, "entries": entries, "unavailable_issues": unavailable, "issue_errors": failures}, nil
}
