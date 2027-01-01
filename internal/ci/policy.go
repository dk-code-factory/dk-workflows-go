package ci

import (
	"regexp"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var fullSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func identity(m value.Map) []any { return []any{m["workflow"], m["job"], m["test"], m["signature"]} }
func matches(entries []any, kind string, context value.Map) []value.Map {
	var found []value.Map
	for _, raw := range entries {
		m := value.Obj(raw)
		if m["kind"] == kind && m["workflow"] == context["workflow"] && (m["job"] == nil || m["job"] == context["job"]) && (kind == "pipeline" || (m["test"] == context["test"] && (m["signature"] == nil || m["signature"] == context["signature"]))) {
			found = append(found, m)
		}
	}
	return found
}

// Excepted reports whether the configured policy covers this exact job or test.
func Excepted(config value.Map, kind string, context value.Map) bool {
	return len(matches(value.List(config["entries"]), kind, context)) > 0
}
func exceptionReceipts(config value.Map, entries []value.Map) []any {
	result := []any{}
	for _, m := range entries {
		result = append(result, value.Map{"id": m["id"], "kind": m["kind"], "reason": m["reason"], "scope": config["source"], "file": config["file"], "fingerprint": config["fingerprint"]})
	}
	return result
}

// Evaluate is pure. Callers must fetch the current exact-head snapshot and
// re-verify the issues; a saved known_flakes result grants no future waiver.
func Evaluate(snapshot, evidence, verification value.Map, repository string, exceptions value.Map) value.Map {
	return evaluate(snapshot, evidence, verification, repository, exceptions, nil)
}

func activeEntries(verification value.Map) []value.Map {
	if !value.Text(verification["checked_at"]) {
		return nil
	}
	var entries []value.Map
	for _, r := range value.List(verification["entries"]) {
		m := value.Obj(r)
		if m["active"] == true && m["issue_state"] == "open" && m["checked_at"] == verification["checked_at"] && m["proof"] != nil {
			entries = append(entries, m)
		}
	}
	return entries
}

func evaluate(snapshot, evidence, verification value.Map, repository string, exceptions value.Map, managed []value.Map) value.Map {
	raw := snapshot["raw_result"]
	if raw == nil {
		raw = snapshot["result"]
	}
	if exceptions == nil {
		exceptions = value.Map{"entries": []any{}, "configured": false, "source": nil, "file": nil}
	}
	checks := value.List(snapshot["checks"])
	if checks == nil {
		checks = []any{}
	}
	out := value.Map{"result": raw, "raw_result": raw, "head": snapshot["head"], "checks": checks, "ignored_failures": []any{}, "blockers": []any{}, "verified_at": verification["checked_at"], "unavailable_issues": verification["unavailable_issues"], "issue_errors": verification["issue_errors"], "exception_config": exceptions}
	for _, key := range []string{"observation", "last_state", "pending_checks", "round_version", "workflows", "required_checks"} {
		if v, ok := snapshot[key]; ok {
			out[key] = v
		}
	}
	block := func(reason string, context value.Map) {
		out["blockers"] = append(value.List(out["blockers"]), value.Merge(value.Map{"reason": reason}, context))
	}
	ignore := func(m value.Map) { out["ignored_failures"] = append(value.List(out["ignored_failures"]), m) }
	if snapshot["result"] == "timeout" {
		out["result"] = "timeout"
		block("CI observation timed out", nil)
		return out
	}
	if (raw == "success" || raw == "failure") && !fullSHA.MatchString(value.String(snapshot["head"])) {
		block("CI snapshot lacks a pinned full head SHA", nil)
		out["result"] = "failure"
		return out
	}
	if raw != "failure" {
		if raw != "success" {
			block(value.String(raw), nil)
			switch raw {
			case "pending", "no_checks", "head_changed":
			default:
				out["result"] = "failure"
			}
		} else {
			valid := len(checks) > 0
			for _, r := range checks {
				b := value.Obj(r)["bucket"]
				valid = valid && (b == "pass" || b == "skipping")
			}
			if !valid {
				block("success lacks complete successful checks", nil)
				out["result"] = "failure"
			}
		}
		return out
	}
	if evidence["repo"] != repository || evidence["head"] != snapshot["head"] || !value.Text(verification["checked_at"]) {
		block("missing exact-head repository evidence or fresh issue verification", nil)
		return out
	}
	if len(checks) == 0 {
		block("missing checks", nil)
	}
	entries := append(activeEntries(verification), managed...)
	failures := 0
	for _, r := range checks {
		check := value.Obj(r)
		bucket := check["bucket"]
		if bucket != "pass" && bucket != "skipping" && bucket != "fail" {
			block("pending, cancelled, or unsupported checks remain", nil)
		}
		if bucket != "fail" {
			continue
		}
		failures++
		link := check["link"]
		var found []value.Map
		for _, item := range value.List(evidence["checks"]) {
			m := value.Obj(item)
			if m["link"] == link {
				found = append(found, m)
			}
		}
		context := value.Map{"link": link}
		if !value.Text(link) || len(found) != 1 {
			block("missing/ambiguous failed check evidence", context)
			continue
		}
		item := found[0]
		valid := item["status"] == "completed" && item["conclusion"] == "failure" && item["error"] == nil
		for _, k := range []string{"run_id", "attempt", "job_id", "workflow", "job"} {
			valid = valid && scalar(item[k]) != ""
		}
		if !valid {
			block("job provenance/conclusion is incomplete", context)
			continue
		}
		provenance := value.Map{}
		for _, k := range []string{"link", "workflow", "job", "run_id", "attempt", "job_id"} {
			provenance[k] = item[k]
		}
		if pipelines := matches(value.List(exceptions["entries"]), "pipeline", item); len(pipelines) > 0 {
			ignore(value.Merge(provenance, value.Map{"issues": []any{}, "exceptions": exceptionReceipts(exceptions, pipelines)}))
			continue
		}
		steps := value.List(item["steps"])
		seen := map[string]bool{}
		valid = len(steps) > 0
		for _, s := range steps {
			key := value.MustDigest(value.Obj(s)["number"])
			if seen[key] {
				valid = false
			}
			seen[key] = true
		}
		if !valid {
			block("missing/ambiguous steps", context)
			continue
		}
		failedSteps := 0
		for _, s := range steps {
			step := value.Obj(s)
			sc := value.Merge(context, value.Map{"step": step["number"]})
			conclusion := step["conclusion"]
			if conclusion == "failure" {
				failedSteps++
			}
			if step["status"] != "completed" || (conclusion != "success" && conclusion != "failure" && conclusion != "skipped") {
				block("cancelled, incomplete, or unsupported step", sc)
				continue
			}
			report := value.Obj(step["report"])
			var failed []value.Map
			for _, t := range value.List(report["tests"]) {
				m := value.Obj(t)
				if m["outcome"] == "fail" {
					failed = append(failed, m)
				}
			}
			if conclusion == "failure" && (report["complete"] != true || len(failed) == 0) {
				block("failed step lacks complete named-test evidence", sc)
				continue
			}
			for _, test := range failed {
				tc := value.Map{"workflow": item["workflow"], "job": item["job"], "test": test["test"], "signature": test["signature"], "outcome": test["outcome"]}
				var related []value.Map
				issues := map[string]bool{}
				for _, entry := range entries {
					if value.Equal(identity(entry), identity(tc)) {
						related = append(related, entry)
						issues[value.String(entry["issue_url"])] = true
					}
				}
				configured := matches(value.List(exceptions["entries"]), "test", tc)
				if report["complete"] != true || (len(related) == 0 && len(configured) == 0) {
					code := "unverified_named_test"
					if report["complete"] != true {
						code = "incomplete_named_test"
					}
					block("test failure has no verified open issue", value.Merge(sc, value.Map{"code": code, "workflow": item["workflow"], "job": item["job"], "test": test["test"], "signature": test["signature"]}))
					continue
				}
				names := []string{}
				for name := range issues {
					names = append(names, name)
				}
				sort.Strings(names)
				ignore(value.Merge(value.Merge(provenance, tc), value.Merge(sc, value.Map{"issues": names, "exceptions": exceptionReceipts(exceptions, configured)})))
			}
		}
		if failedSteps == 0 {
			block("job failure has no failed step", context)
		}
	}
	if failures == 0 {
		block("no classifiable failed check", nil)
	}
	if len(value.List(out["blockers"])) == 0 && len(value.List(out["ignored_failures"])) > 0 {
		configured := false
		for _, r := range value.List(out["ignored_failures"]) {
			configured = configured || len(value.List(value.Obj(r)["exceptions"])) > 0
		}
		out["result"] = "known_flakes"
		out["summary"] = "CI red; accepted known flakes"
		if configured {
			out["result"] = "accepted_exceptions"
			out["summary"] = "CI red; accepted configured exceptions"
		}
	}
	return out
}
