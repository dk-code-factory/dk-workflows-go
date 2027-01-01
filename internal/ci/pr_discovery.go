package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Ignore run and attempt numbers so another rerun cannot repeat discovery.
func failureKey(ctx context.Context, evidence value.Map) (string, error) {
	sortByDigest := func(rows []any) error {
		type keyed struct {
			digest string
			row    any
		}
		keys := make([]keyed, len(rows))
		for i, row := range rows {
			if err := checkTime(ctx, "discovery fingerprint"); err != nil {
				return err
			}
			keys[i] = keyed{registryDigest(row), row}
		}
		slices.SortFunc(keys, func(a, b keyed) int { return strings.Compare(a.digest, b.digest) })
		for i, key := range keys {
			rows[i] = key.row
		}
		return ctx.Err()
	}
	failures := []any{}
	for _, raw := range value.List(evidence["checks"]) {
		item := value.Obj(raw)
		tests, steps := []any{}, []any{}
		for _, s := range value.List(item["steps"]) {
			step := value.Obj(s)
			report := value.Obj(step["report"])
			if step["conclusion"] == "failure" {
				steps = append(steps, value.Map{"name": step["name"], "conclusion": "failure", "reason": report["reason"]})
			}
			for _, t := range value.List(report["tests"]) {
				test := value.Obj(t)
				if test["outcome"] == "fail" {
					tests = append(tests, []any{item["workflow"], item["job"], test["test"], test["signature"]})
				}
			}
		}
		if err := sortByDigest(tests); err != nil {
			return "", err
		}
		failures = append(failures, value.Map{"workflow": item["workflow"], "job": item["job"], "check_name": item["check_name"], "check_workflow": item["check_workflow"], "tests": tests, "error": item["error"], "steps": steps})
	}
	if err := sortByDigest(failures); err != nil {
		return "", err
	}
	return registryDigest(value.Map{"head": evidence["head"], "failures": failures}), nil
}

func (r Registry) searchTests(ctx context.Context, api github.API, targets []value.Map, limit int, report value.Map) ([]value.Map, error) {
	_, repo, _ := strings.Cut(r.Repository, "/")
	names := []string{}
	for _, target := range targets {
		names = append(names, value.String(target["test"]))
	}
	slices.Sort(names)
	found := []value.Map{}
	seen := map[int]bool{}
	queries := 0
	names = slices.Compact(names)
	more := false
	defer func() {
		report["queries"] = queries
		report["open_issues"] = len(found)
		if len(found) == limit || len(names) > limit || more {
			report["limits_reached"] = []any{"open_issues"}
		}
	}()
	for _, name := range names {
		if queries >= limit || len(found) >= limit {
			more = true
			break
		}
		quoted, _ := json.Marshal(name)
		query := url.Values{"q": {"repo:" + repo + " is:issue is:open " + string(quoted) + " in:title,body"}, "sort": {"updated"}, "order": {"desc"}}
		size := min(100, limit-len(found))
		for page := 1; queries < limit && len(found) < limit; page++ {
			queries++
			if err := Phase(ctx, "search named failures"); err != nil {
				return nil, err
			}
			raw, err := api.Call(ctx, "GET", fmt.Sprintf("search/issues?%s&per_page=%d&page=%d", query.Encode(), size, page), nil)
			data := value.Obj(raw)
			rows := value.List(data["items"])
			if err != nil || rows == nil || len(rows) > size || data["incomplete_results"] == true {
				return nil, errors.New("targeted issue search unavailable")
			}
			for _, row := range rows {
				issue := value.Obj(row)
				n, err := issueNumber(r.Repository, value.String(issue["html_url"]))
				if err != nil || !value.Equal(issue["number"], n) || issue["state"] != "open" || issue["pull_request"] != nil {
					return nil, errors.New("unexpected issue search result")
				}
				if !seen[n] {
					found = append(found, issue)
					seen[n] = true
				}
				if len(found) == limit {
					break
				}
			}
			if len(rows) < size || page*size >= value.Int(data["total_count"]) {
				break
			}
			if queries == limit {
				more = true
			}
		}
	}
	return found, nil
}

// SaveEvidence stores a content-addressed private discovery source or report.
func (r Registry) SaveEvidence(data value.Map) (string, error) {
	raw, err := value.Canonical(data)
	if err != nil {
		return "", err
	}
	path, err := r.evidencePath(value.Hash(raw) + ".json")
	if err != nil {
		return "", err
	}
	return path, storage.Atomic(path, raw)
}

// ClassifyPR refreshes prior links on every call. Only the first observer of
// an entirely named failure may search, including across process restarts.
func (r Registry) ClassifyPR(ctx context.Context, api github.API, snapshot, evidence, options, exceptions, current value.Map) (value.Map, error) {
	managed := activeEntries(current)
	targets := []value.Map{}
	for _, raw := range value.List(evidence["checks"]) {
		item := value.Obj(raw)
		for _, s := range value.List(item["steps"]) {
			step := value.Obj(s)
			for _, t := range value.List(value.Obj(step["report"])["tests"]) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				test := value.Obj(t)
				if test["outcome"] != "fail" {
					continue
				}
				target := value.Merge(test, value.Map{"workflow": item["workflow"], "job": item["job"]})
				if slices.ContainsFunc(managed, func(entry value.Map) bool { return value.Equal(identity(entry), identity(target)) }) || Excepted(exceptions, "pipeline", target) || Excepted(exceptions, "test", target) {
					continue
				}
				targets = append(targets, target)
			}
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	partial, _ := ctx.Value(diagnosticsKey{}).(value.Map)
	if partial == nil {
		partial = value.Map{}
	}
	retained := evidence
	if currentChecks := value.Obj(partial["current"]); currentChecks != nil {
		retained = currentChecks
	}
	evidencePath, err := r.SaveEvidence(retained)
	if err != nil {
		return nil, err
	}
	partial["evidence_file"] = evidencePath
	refresh := func(numbers []int) (value.Map, error) {
		verified, err := r.Synchronize(ctx, api, numbers, targets)
		if err != nil {
			return nil, err
		}
		decision := evaluate(snapshot, evidence, verified, r.Repository, exceptions, managed)
		decision["evidence_file"] = evidencePath
		partial["blockers"], partial["issue_errors"] = decision["blockers"], decision["issue_errors"]
		return decision, nil
	}
	decision, err := refresh(nil)
	if err != nil {
		return nil, err
	}
	if ctx.Value(skipDiscoveryKey{}) == true {
		return decision, nil
	}
	blockers := value.List(decision["blockers"])
	if len(blockers) == 0 || slices.ContainsFunc(blockers, func(raw any) bool { return value.Obj(raw)["code"] != "unverified_named_test" }) {
		return decision, nil
	}
	limit := value.Int(options["max_issues"])
	if limit < 1 || limit > 500 {
		return nil, errors.New("expected 1..500 issues")
	}
	key, err := failureKey(ctx, evidence)
	if err != nil {
		return nil, err
	}
	if len(value.List(exceptions["entries"])) > 0 {
		key = registryDigest(value.Map{"failure": key, "exceptions": exceptions["fingerprint"]})
	}
	legacy := key
	if limit != 500 || value.Int(options["lookback_days"]) != 30 || value.Int(options["max_runs"]) != 100 {
		legacy = registryDigest(value.Map{"failure": key, "discovery_options": options})
	}
	if limit != 500 {
		key = registryDigest(value.Map{"failure": key, "pr_issue_limit": limit})
	}
	data, err := r.Load()
	if err != nil {
		return nil, err
	}
	scans := value.Obj(data["scans"])
	if _, ok := scans[legacy]; ok {
		return decision, nil
	}
	if _, ok := scans[key]; ok {
		return decision, nil
	}
	missing := []value.Map{}
	seen := map[string]bool{}
	for _, row := range blockers {
		if err := checkTime(ctx, "discovery targets"); err != nil {
			return nil, err
		}
		b := value.Obj(row)
		id := registryDigest(identity(b))
		if !seen[id] {
			missing = append(missing, value.Map{"workflow": b["workflow"], "job": b["job"], "test": b["test"], "signature": b["signature"], "outcome": "fail"})
			seen[id] = true
		}
	}
	path, err := r.SaveEvidence(value.Map{"head": snapshot["head"], "fingerprint": key, "targets": missing})
	if err != nil {
		return nil, err
	}
	partial["targets_file"] = path
	claim := value.Map{"fingerprint": key, "limits": value.Map{"open_issues": limit}, "limits_reached": []any{}, "missing": []any{}, "head": snapshot["head"], "status": "running", "started_at": time.Now().UTC().Format(time.RFC3339Nano), "targets_file": path, "target_count": len(missing)}
	duplicate := errors.New("scan already claimed")
	err = r.update(ctx, func(data value.Map) error {
		scans := value.Obj(data["scans"])
		if _, ok := scans[legacy]; ok {
			return duplicate
		}
		if _, ok := scans[key]; ok {
			return duplicate
		}
		scans[key] = claim
		return nil
	})
	if errors.Is(err, duplicate) {
		return decision, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 100*time.Millisecond)
		defer cancel()
		if ctx.Err() != nil {
			claim["status"] = "timed_out"
		} else if claim["status"] == "running" {
			claim["status"] = "failed"
		}
		claim["finalization_grace_seconds"] = 0.1
		claim["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if err := r.update(grace, func(data value.Map) error { value.Obj(data["scans"])[key] = claim; return nil }); err != nil {
			claim["registry_status"] = "pending"
			claim["finalization_error"] = err.Error()
		} else {
			claim["registry_status"] = "recorded"
		}
	}()
	partial["discovery"] = claim
	decision["discovery"] = claim
	issues, searchErr := r.searchTests(ctx, api, missing, limit, claim)
	if searchErr != nil {
		claim["missing"] = []any{searchErr.Error()}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		issues = []value.Map{}
	}
	file, err := r.SaveEvidence(value.Map{"open_issues": issues})
	if err != nil {
		return nil, err
	}
	claim["evidence_file"] = file
	if searchErr != nil {
		return decision, nil
	}
	numbers, err := r.CandidateIssues(ctx, issues, missing)
	if err != nil {
		return nil, err
	}
	decision, err = refresh(numbers)
	if err != nil {
		return nil, err
	}
	claim["status"] = "completed"
	decision["discovery"] = claim
	return decision, nil
}
