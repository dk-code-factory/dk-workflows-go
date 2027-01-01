package workflow

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func retryCheckDigest(snapshot value.Map) string {
	hashes := []string{}
	for _, row := range value.List(snapshot["checks"]) {
		hashes = append(hashes, value.MustDigest(row))
	}
	slices.Sort(hashes)
	return value.MustDigest(hashes)
}

func (r *Runtime) InspectRetry(ctx context.Context, head string, decision, behavior value.Map) (value.Map, error) {
	if !publicationSHA.MatchString(head) || decision["head"] != head || decision["result"] != "failure" || decision["raw_result"] != nil && decision["raw_result"] != "failure" {
		return nil, errors.New("a failing CI decision on the pinned head is required")
	}
	return ci.Classify(ctx, time.Minute, nil, func(call context.Context) (value.Map, error) {
		return r.evidenceReader().inspectRetry(call, head, decision, behavior, 0)
	})
}

func (r *Runtime) inspectRetry(ctx context.Context, head string, decision, behavior value.Map, selected int) (value.Map, error) {
	pin, err := r.ObserveBoundary(ctx, "ci")
	if err != nil {
		return nil, err
	}
	p := pin.Pull
	if p.Head != head {
		return nil, errors.New("PR head changed before retry diagnosis")
	}
	snapshot, err := github.CheckSnapshot(ctx, r.API, p)
	if err != nil || selected == 0 && (snapshot["result"] != "failure" || retryCheckDigest(decision) != retryCheckDigest(snapshot)) {
		return nil, errors.New("failure snapshot changed before retry diagnosis")
	}
	prompt, err := r.Engine.Config.Behavior("dk-workflows:dk-ci", "failure-diagnosis", r.Repository, r.Engine.Upstream, behavior, nil)
	if err != nil {
		return nil, err
	}
	changes, digest, err := github.RetryChanges(ctx, r.API, p)
	if err != nil {
		return nil, err
	}
	root, err := r.Locations.Path("ci")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "retry", value.MustDigest(r.PR))
	if resolved, err := storage.PrivateRoot(dir, r.Directory); err != nil || resolved != dir {
		return nil, errors.New("private retry evidence directory required")
	}
	c, err := newFlakeCollector(r.API, r.Repository, flakeMaxJobReads)
	if err != nil {
		return nil, err
	}
	groups := map[int]map[int]string{}
	checks := map[int][]any{}
	blockers, runs := []any{}, []any{}
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		id, job, ok := c.linkedJob(check)
		if selected != 0 && id != selected {
			continue
		}
		if ok {
			checks[id] = append(checks[id], raw)
		}
		if check["bucket"] != "fail" && check["bucket"] != "cancel" {
			continue
		}
		if !ok || check["bucket"] != "fail" || check["conclusion"] != "failure" && check["conclusion"] != "timed_out" {
			blockers = append(blockers, value.Map{"link": check["link"], "reason": "unsupported failed check"})
			continue
		}
		if groups[id] == nil {
			groups[id] = map[int]string{}
		}
		if _, ok := groups[id][job]; ok {
			return nil, errors.New("ambiguous repeated job link")
		}
		groups[id][job] = value.String(check["name"])
	}
	if len(groups) > flakeMaxJobReads {
		return nil, errors.New("too many failed workflows for retry diagnosis")
	}
	revisions := value.Map{"pr": p.URL, "head": p.Head, "base": p.Base, "head_repo": p.HeadRepository, "head_id": p.HeadRepositoryID, "base_id": p.BaseRepositoryID, "head_ref": p.HeadRef, "base_ref": p.BaseRef, "changes": digest, "behavior": prompt.Fingerprint}
	for _, id := range slices.Sorted(maps.Keys(groups)) {
		if err := ci.Phase(ctx, "capture failed attempt"); err != nil {
			return nil, err
		}
		attempt, err := github.RetryAttempt(ctx, r.API, p, id, groups[id])
		if err != nil {
			blockers = append(blockers, value.Map{"run_id": id, "reason": "failed attempt provenance or logs unavailable"})
			continue
		}
		metadata := value.Obj(attempt.Source["run"])
		// Repository descriptions and actor avatars do not govern diagnosis.
		for _, field := range []string{"repository", "head_repository", "actor", "triggering_actor"} {
			if profile := value.Obj(metadata[field]); profile != nil {
				key := "login"
				if field == "repository" || field == "head_repository" {
					key = "full_name"
				}
				metadata[field] = value.Map{"id": profile["id"], key: profile[key]}
			}
		}
		source, err := value.Canonical(attempt.Source)
		if err != nil {
			return nil, err
		}
		sourceFile := filepath.Join(dir, value.Hash(source)+".json")
		archiveFile := filepath.Join(dir, value.Hash(attempt.Archive)+".zip")
		if err := storage.Atomic(sourceFile, source); err != nil {
			return nil, err
		}
		if err := storage.Atomic(archiveFile, attempt.Archive); err != nil {
			return nil, err
		}
		row := value.Map{"run_id": id, "attempt": metadata["run_attempt"], "workflow": metadata["path"], "jobs": attempt.Jobs, "log_members": attempt.Members, "source_file": sourceFile, "archive_file": archiveFile}
		row["capture"] = value.MustDigest(value.Map{"revisions": revisions, "run": row, "checks": retryCheckDigest(value.Map{"checks": checks[id]})})
		runs = append(runs, row)
	}
	_, latest, err := github.RetryChanges(ctx, r.API, p)
	if err != nil || latest != digest {
		return nil, errors.New("PR files changed during retry diagnosis")
	}
	for _, raw := range runs {
		item := value.Obj(raw)
		latest, err := c.currentRun(ctx, head, value.Int(item["run_id"]))
		if err != nil || !value.Equal(latest["run_attempt"], item["attempt"]) || latest["path"] != item["workflow"] || latest["conclusion"] != "failure" && latest["conclusion"] != "timed_out" {
			return nil, errors.New("workflow changed during retry diagnosis")
		}
	}
	fresh, err := github.CheckSnapshot(ctx, r.API, p)
	if err != nil || !sameFlakeRound(snapshot, fresh) {
		return nil, errors.New("checks changed during retry diagnosis")
	}
	if err := r.CheckBoundary(ctx, "ci", pin); err != nil {
		return nil, err
	}
	current, err := r.Engine.Config.Behavior("dk-workflows:dk-ci", "failure-diagnosis", r.Repository, r.Engine.Upstream, behavior, nil)
	if err != nil || current.Fingerprint != prompt.Fingerprint {
		return nil, errors.New("CI diagnosis behavior changed during capture")
	}
	capture := value.MustDigest(value.Map{"revisions": revisions, "checks": retryCheckDigest(snapshot), "runs": runs, "blockers": blockers})
	return value.Map{"pr": p.URL, "head": head, "base": p.Base, "changes": changes, "diff_command": []string{"gh", "pr", "diff", p.URL}, "behavior": value.Clone(prompt), "runs": runs, "blockers": blockers, "capture": capture, "ci_satisfied": false}, nil
}

// PrepareRetries writes only private intents. It grants no permission to dispatch.
func (r *Runtime) PrepareRetries(ctx context.Context, head string, decision, behavior, diagnosis value.Map, limit int) (value.Map, error) {
	return r.PrepareSelectedRetry(ctx, head, decision, behavior, diagnosis, limit, nil)
}

// PrepareSelectedRetry applies an explicit request only to its named failed
// workflow. A nil selection preserves automatic multi-workflow preparation.
func (r *Runtime) PrepareSelectedRetry(ctx context.Context, head string, decision, behavior, diagnosis value.Map, limit int, selection value.Map) (value.Map, error) {
	if selection != nil {
		if len(selection) != 4 || selection["head"] != head || value.Int(selection["run_id"]) < 1 || value.Int(selection["attempt"]) < 1 {
			return nil, errors.New("explicit retry requires the exact head, run_id, attempt and user_retry")
		}
		if err := publication.ValidateUserRetry(selection["user_retry"]); err != nil {
			return nil, err
		}
	}
	if limit < 0 || limit > 3 {
		return nil, errors.New("automatic retry limit must be 0..3")
	}
	inspection, err := r.InspectRetry(ctx, head, decision, behavior)
	if err != nil {
		return nil, err
	}
	eligible, blockers, err := ci.RetryDiagnoses(ctx, inspection, diagnosis)
	if err != nil {
		return nil, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	if selection != nil {
		var selected value.Map
		for _, a := range eligible {
			if value.Equal(a["run_id"], selection["run_id"]) && value.Equal(a["attempt"], selection["attempt"]) {
				selected = a
			}
		}
		if selected == nil {
			return nil, errors.New("selected attempt is not eligible for a retry")
		}
		selected["user_retry"] = value.Clone(selection["user_retry"])
		eligible = []value.Map{selected}
	}
	operations := []any{}
	for _, approved := range eligible {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		approved["automatic_limit"] = limit
		approved["behavior"] = behavior
		approved["upstream"] = r.Engine.Upstream
		expected := value.Map{"head": head, "base": inspection["base"]}
		op, err := journal.Prepare(ctx, "ci-rerun", r.PR, expected, approved)
		if err != nil {
			blockers = append(blockers, value.Map{"run_id": approved["run_id"], "reason": err.Error()})
			continue
		}
		action := "publish"
		switch op["status"] {
		case "pending":
			action = "reconcile"
		case "verified":
			action = "observe"
		}
		operations = append(operations, value.Map{"run_id": approved["run_id"], "attempt": approved["attempt"], "operation": op["operation"], "status": op["status"], "next_action": action})
	}
	return value.Map{"operations": operations, "blockers": blockers, "ci_satisfied": false}, ctx.Err()
}
