package ci

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r Registry) Report(verification, target value.Map, history bool) (value.Map, error) {
	saved, err := r.Load()
	if err != nil {
		return nil, err
	}
	result := maps.Clone(verification)
	if result == nil {
		result = value.Map{"stored_only": true, "entries": sortedEntries(saved, nil)}
	}
	result["registry_file"] = r.Path
	linked := map[string]bool{}
	for _, raw := range value.Obj(saved["entries"]) {
		linked[value.MustDigest(identity(value.Obj(raw)))] = true
	}
	unlinked, observations := []any{}, []any{}
	for _, raw := range value.List(saved["observations"]) {
		item := value.Obj(raw)
		if target != nil && (item["workflow"] != target["workflow"] || item["job"] != target["job"] || item["test"] != target["test"] || item["outcome"] == "fail" && item["signature"] != target["signature"]) {
			continue
		}
		if history {
			observations = append(observations, item)
		}
		if item["outcome"] == "fail" && !linked[value.MustDigest(identity(item))] {
			unlinked = append(unlinked, item)
		}
	}
	result["unlinked_candidates"] = unlinked
	if history {
		result["observations"] = observations
	}
	return result, nil
}

func CompactFlakes(report value.Map, offset, limit int) (value.Map, error) {
	if offset < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("nonnegative offset and page limit 1..100 required")
	}
	out := maps.Clone(report)
	verification := value.Obj(report["verification"])
	if verification == nil {
		verification = report
	}
	for _, k := range []string{"verification", "observations", "targets", "entries", "unlinked_candidates"} {
		delete(out, k)
	}
	items := []any{}
	counts := value.Map{}
	add := func(item value.Map, status string) {
		row := value.Map{"workflow": item["workflow"], "job": item["job"], "test": item["test"], "signature": item["signature"], "status": status}
		if status != "unlinked" {
			row["issue_url"] = item["issue_url"]
		}
		items = append(items, row)
	}
	for _, raw := range value.List(verification["entries"]) {
		item := value.Obj(raw)
		status := value.String(item["status"])
		if status == "" {
			status = "candidate"
		}
		counts[status] = value.Int(counts[status]) + 1
		add(item, status)
	}
	seen := map[string]bool{}
	for _, raw := range value.List(report["unlinked_candidates"]) {
		item := value.Obj(raw)
		key := value.MustDigest(identity(item))
		if !seen[key] {
			add(item, "unlinked")
			seen[key] = true
		}
	}
	slices.SortFunc(items, func(a, b any) int {
		x, y := value.Obj(a), value.Obj(b)
		for _, k := range []string{"workflow", "job", "test", "signature", "issue_url"} {
			if n := cmp.Compare(value.String(x[k]), value.String(y[k])); n != 0 {
				return n
			}
		}
		return 0
	})
	start := min(offset, len(items))
	end := start + min(limit, len(items)-start)
	out["counts"], out["total"], out["unlinked_candidates"] = counts, len(items), len(seen)
	out["entries"], out["next_offset"] = items[start:end], nil
	if end < len(items) {
		out["next_offset"] = end
	}
	out["checked_at"], out["target_count"] = verification["checked_at"], len(value.List(report["targets"]))
	missing := value.List(report["missing"])
	unavailable := value.List(verification["unavailable_issues"])
	out["missing"], out["missing_count"] = append([]any{}, missing[:min(limit, len(missing))]...), len(missing)
	out["unavailable_issues"], out["unavailable_issue_count"] = append([]any{}, unavailable[:min(limit, len(unavailable))]...), len(unavailable)
	issues := value.Obj(verification["issue_errors"])
	preview := value.Map{}
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		if len(preview) == limit {
			break
		}
		preview[key] = issues[key]
	}
	out["issue_errors"], out["issue_error_count"] = preview, len(issues)
	return out, nil
}

// CandidateIssues narrows an inventory to plausible links. Search/list data
// only selects numbers. Synchronize then reads each selected issue directly.
func (r Registry) CandidateIssues(ctx context.Context, issues []value.Map, targets []value.Map) ([]int, error) {
	saved, err := r.Load()
	if err != nil {
		return nil, err
	}
	tests := map[string]bool{}
	for _, target := range targets {
		tests[value.String(target["test"])] = true
	}
	if targets == nil {
		for _, raw := range value.List(saved["observations"]) {
			row := value.Obj(raw)
			if row["outcome"] == "fail" {
				tests[value.String(row["test"])] = true
			}
		}
	}
	var numbers []int
	for _, issue := range issues {
		text := value.String(issue["title"]) + "\n" + value.String(issue["body"])
		for test := range tests {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if strings.Contains(text, test) || strings.Contains(text, "\x60\x60\x60dk-flaky") {
				numbers = append(numbers, value.Int(issue["number"]))
				break
			}
		}
	}
	return numbers, nil
}
