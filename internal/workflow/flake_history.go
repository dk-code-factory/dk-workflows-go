package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const historyAttemptLimit = 200
const historyJobLimit = 200
const historyObservationLimit = 4096

type historyScan struct {
	listingFile                    string
	followup                       *followupJob
	collector                      *flakeCollector
	cache                          string
	cached                         int
	cacheErrors                    int
	job, test                      string
	selectedJobs                   map[string]bool
	attempts, jobs                 int
	limited                        bool
	observations, missing, sources []any
}

func (s *historyScan) includeJob(name string) bool {
	return (s.job == "" || s.job == name) && (s.selectedJobs == nil || s.selectedJobs[name])
}

func (s *historyScan) full() bool {
	return s.jobs >= historyJobLimit || len(s.observations) >= historyObservationLimit || len(s.missing) >= 100
}

func (s *historyScan) collect(ctx context.Context, run github.HistoryRun, attempt int) error {
	if err := ci.Phase(ctx, "historical attempt"); err != nil {
		return err
	}
	s.attempts++
	reader, rows, source, err := github.HistoryAttempt(ctx, s.collector.api, s.collector.repo, run, attempt)
	if err != nil {
		return err
	}
	path := s.cachePath(run, attempt, source)
	if s.followup != nil {
		if err := s.followup.validate(rows, s.job); err != nil {
			return err
		}
		s.followup.source = source
	}
	item := value.Map{"run": run.ID, "attempt": attempt, "head": run.Head, "workflow": run.Workflow}
	s.sources = append(s.sources, item)
	if s.reuse(ctx, path, source, run, attempt, rows, item) {
		if s.followup == nil {
			return nil
		}
		if len(s.followup.missing(s.observations)) == 0 {
			s.followup.file = path
			return nil
		}
		// A history scan may omit successful steps that had no parseable logs.
		// Refresh the exact linked attempt once before declaring evidence missing.
		s.cached, s.jobs, s.observations = 0, 0, nil
	}
	metadata, err := reader.Source()
	if err != nil || value.Hash(metadata) != source || len(metadata) > maxHistoryCacheBytes {
		return errors.New("historical source differs from checked inventory or exceeds bound")
	}
	if err = s.saveSource(item, "source", ".json", metadata); err != nil {
		return err
	}
	delete(item, "archive_file")
	delete(item, "archive_digest")
	capture := github.WithAttemptSources(ctx, func(metadata value.Map, archive []byte) error {
		if metadata != nil || item["archive_file"] != nil {
			return nil
		}
		return s.saveSource(item, "archive", ".zip", archive)
	})
	missingBefore := len(s.missing)
	// Cache complete job evidence independently of the requested test.
	// Only filtered observations may reach the report and registry.
	var attemptRows []any
	complete := true
	matched := false
	for _, raw := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := value.Obj(raw)
		if !s.includeJob(value.String(row["name"])) {
			continue
		}
		matched = true
		if s.full() {
			s.limited = true
			complete = false
			break
		}
		s.jobs++
		id := value.Int(row["id"])
		missing := func(step int, reason string) {
			if len(s.missing) >= 100 {
				s.limited = true
				return
			}
			s.missing = append(s.missing, value.Map{"run": run.ID, "attempt": attempt, "job": id, "step": step, "reason": reason})
		}
		job, err := github.FlakeAttempt(capture, reader, s.collector.repo, run.ID, attempt, id)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, github.ErrAccessDenied) {
				return err
			}
			missing(0, "job identity, status or logs unavailable")
			continue
		}
		// Artifact-backed shard reports also depend on separately expiring
		// artifacts. Re-fetch them until their own digest can be revalidated.
		if goShardJob.MatchString(job.Job) {
			complete = false
		}
		for _, step := range job.Steps {
			report, digest, err := s.collector.namedTests(ctx, job, step, s.test)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, github.ErrAccessDenied) {
					return err
				}
				if step.Conclusion == "failure" {
					missing(step.Number, "incomplete named test report")
				}
				continue
			}
			for _, test := range report {
				if err := ctx.Err(); err != nil {
					return err
				}
				selected := s.test == "" || test.Test == s.test
				if len(attemptRows) >= historyObservationLimit {
					complete = false
				}
				if !selected && !complete {
					continue
				}
				observation := value.Map{"workflow": job.Workflow, "workflow_id": job.WorkflowID, "job": job.Job, "test": test.Test, "signature": test.Signature, "outcome": test.Outcome, "evidence": value.Clone(flakeRunProof(job, step, digest)), "source_digest": source, "archive_member": step.ArchiveMember, "archive_file": item["archive_file"], "source_file": item["source_file"]}
				if complete {
					attemptRows = append(attemptRows, observation)
				}
				if !selected {
					continue
				}
				if len(s.observations) >= historyObservationLimit {
					s.limited = true
					return nil
				}
				s.observations = append(s.observations, observation)
			}
		}
	}
	if s.followup != nil && len(s.followup.missing(s.observations)) > 0 {
		complete = false
	}
	if complete && s.cache != "" && ctx.Err() == nil && len(s.missing) == missingBefore && len(attemptRows) > 0 {
		if saved, err := s.saveAttempt(path, source, value.String(item["archive_digest"]), attemptRows); err != nil {
			s.cacheErrors++
		} else if saved && s.followup != nil {
			s.followup.file = path
		}
	}
	if !matched {
		return errors.New("target job absent from attempt")
	}
	return nil
}

// History is candidate evidence only. It never changes the issue-backed
// registry or turns a historical result into permission to rerun a check.
func (r *Runtime) flakeHistory(ctx context.Context, request Request, raw value.Map) (Outcome, error) {
	return r.scanHistory(ctx, request, raw, nil)
}
func (r *Runtime) scanHistory(ctx context.Context, request Request, raw value.Map, jobs map[string]bool) (Outcome, error) {
	for _, key := range []string{"workflow", "job", "test"} {
		if v, ok := raw[key]; ok && !value.Text(v) {
			return Outcome{}, errors.New("history filters require nonempty text")
		}
	}
	if raw["job"] != nil && raw["workflow"] == nil || raw["test"] != nil && raw["job"] == nil {
		return Outcome{}, errors.New("filter by workflow, then job, then test")
	}
	settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return Outcome{}, err
	}
	days, limit := value.Int(settings.Options["lookback_days"]), value.Int(settings.Options["max_runs"])
	if days < 1 || days > 365 || limit < 1 || limit > 100 {
		return Outcome{}, errors.New("history requires 1..365 days and 1..100 runs")
	}
	c, err := newFlakeCollector(r.API, r.Repository, historyJobLimit)
	if err != nil {
		return Outcome{}, err
	}
	root, err := r.Locations.Path("ci")
	if err != nil {
		return Outcome{}, err
	}
	dir := filepath.Join(root, "history", value.MustDigest(c.repository))
	if r.Directory != "" {
		if err := storage.OutsideCheckout(dir, r.Directory); err != nil {
			return Outcome{}, err
		}
	}
	registry, err := ci.OpenRegistry(r.Locations, r.Directory, r.Repository)
	if err != nil {
		return Outcome{}, err
	}
	listing, err := github.HistoryRuns(ctx, c.api, c.repo, value.String(raw["workflow"]), c.now.AddDate(0, 0, -days), limit)
	if err != nil {
		return Outcome{}, err
	}
	listingFile, err := registry.SaveEvidence(listing.Response)
	if err != nil {
		return Outcome{}, err
	}
	runs, limited := listing.Runs, listing.Limited
	cache := filepath.Join(dir, "attempts")
	resolved, err := storage.ResolveExisting(cache)
	if err != nil || resolved != cache {
		return Outcome{}, errors.New("private history cache path required")
	}
	s := historyScan{listingFile: listingFile, collector: c, selectedJobs: jobs, cache: cache, job: value.String(raw["job"]), test: value.String(raw["test"]), limited: limited, observations: []any{}, missing: []any{}}
	// Reserve time to persist an honest partial report when a long history
	// exceeds the evidence budget. Never detach from caller cancellation.
	scanCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
scan:
	for _, run := range runs {
		for n := 1; n <= run.Attempts; n++ {
			if s.attempts >= historyAttemptLimit || s.full() {
				s.limited = true
				break scan
			}
			if err := s.collect(scanCtx, run, n); err != nil {
				if ctx.Err() != nil || errors.Is(err, github.ErrAccessDenied) {
					return Outcome{}, s.interrupted(err)
				}
				if scanCtx.Err() != nil {
					s.missing = append(s.missing, value.Map{"run": run.ID, "attempt": n, "reason": scanCtx.Err().Error()})
					s.limited = true
					break scan
				}
				s.missing = append(s.missing, value.Map{"run": run.ID, "attempt": n, "reason": "attempt, inventory or target unavailable"})
			}
		}
	}
	if err := ci.Phase(ctx, "record history"); err != nil {
		return Outcome{}, s.interrupted(err)
	}
	report := value.Map{"schema_version": 1, "repository": c.repository, "checked_at": c.now.Format(time.RFC3339Nano), "filters": raw, "selected_jobs": jobs, "lookback_days": days, "max_runs": limit, "runs": len(runs), "attempts": s.attempts, "attempt_sources": s.sources, "runs_file": listingFile, "cached_attempts": s.cached, "cache_write_errors": s.cacheErrors, "jobs": s.jobs, "limited": s.limited, "missing": s.missing, "observations": s.observations, "authority": false}
	digest := value.MustDigest(report)
	path := filepath.Join(dir, digest+".json")
	if err := storage.Write(path, report); err != nil {
		return Outcome{}, err
	}
	if err := registry.Save(ctx, historyObservations(c.repository, s.observations)); err != nil {
		return Outcome{}, err
	}
	delete(report, "attempt_sources")
	report["registry_file"] = registry.Path
	report["evidence_file"], report["digest"] = path, digest
	report["observation_count"] = len(s.observations)
	report["observations"] = s.observations[:min(20, len(s.observations))]
	report["missing_count"] = len(s.missing)
	report["missing"] = s.missing[:min(20, len(s.missing))]
	return complete(request, report), nil
}
