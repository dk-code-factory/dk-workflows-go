package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const ciFlakesSkill = "dk-workflows:dk-ci-flakes"
const flakeMaxJobReads = 24

// Keep the original API on the runtime used for publication.
func (r Runtime) evidenceReader() *Runtime {
	r.API = ci.EvidenceAPI(r.API)
	return &r
}

func (r *Runtime) observeRoundFlakes(ctx context.Context, request Request, pin github.LifecyclePin, snapshot value.Map) (value.Map, error) {
	exceptions, err := r.Engine.Config.CIExceptions(r.Repository)
	if err != nil {
		return nil, err
	}
	if !value.Equal(snapshot["round_version"], 1) {
		store, err := r.decisionStore()
		if err != nil {
			return nil, err
		}
		records, err := store.CurrentFlakes(r.PR)
		if err != nil || len(value.List(exceptions["entries"])) == 0 && !slices.ContainsFunc(records, supportedFlakeScope) {
			return nil, err
		}
		initial := snapshot
		snapshot, err = github.RoundSnapshot(ctx, r.API, pin.Pull)
		if err != nil || snapshot["result"] != initial["result"] || snapshot["head"] != initial["head"] {
			return nil, errors.Join(err, errors.New("current exact failed workflow attempt unavailable"))
		}
	}
	verified, err := r.classifyRound(ctx, pin.Pull, snapshot, exceptions, &request)
	if err != nil || verified == nil {
		return nil, err
	}
	fresh, err := github.RoundSnapshot(ctx, r.API, pin.Pull)
	if err != nil || !sameFlakeRound(snapshot, fresh) {
		return nil, errors.Join(err, errors.New("CI attempt changed while revalidating flaky-test evidence"))
	}
	if err := r.CheckBoundary(ctx, "ci", pin, request); err != nil {
		return nil, err
	}
	current, err := r.Engine.Config.CIExceptions(r.Repository)
	if err != nil || current["fingerprint"] != exceptions["fingerprint"] {
		return nil, errors.Join(err, errors.New("CI exceptions changed during classification"))
	}
	return verified, nil
}

func sameFlakeRound(original, fresh value.Map) bool {
	if original["head"] != fresh["head"] || original["result"] != fresh["result"] {
		return false
	}
	for _, key := range []string{"checks", "workflows", "required_checks"} {
		digests := func(rows []any) []string {
			keys := make([]string, len(rows))
			for i, row := range rows {
				keys[i] = value.MustDigest(row)
			}
			slices.Sort(keys)
			return keys
		}
		if !slices.Equal(digests(value.List(original[key])), digests(value.List(fresh[key]))) {
			return false
		}
	}
	return true
}

func flakeRoundJobs(snapshot value.Map) ([]value.Map, error) {
	if snapshot["result"] != "failure" || !value.Equal(snapshot["round_version"], 1) ||
		value.List(snapshot["required_checks"]) == nil || value.List(snapshot["workflows"]) == nil {
		return nil, errors.New("failed current CI round and required checks are unavailable")
	}
	checks := value.List(snapshot["checks"])
	for _, raw := range value.List(snapshot["required_checks"]) {
		required := value.Obj(raw)
		if !slices.ContainsFunc(checks, func(raw any) bool {
			check := value.Obj(raw)
			return check["name"] == required["name"] && (value.Int(required["app_id"]) == 0 || value.Equal(check["app_id"], required["app_id"]))
		}) {
			return nil, errors.New("required CI check is missing")
		}
	}
	var jobs []value.Map
	for _, raw := range checks {
		check := value.Obj(raw)
		switch check["bucket"] {
		case "pass":
			continue
		case "fail":
			if check["app"] != "github-actions" || check["status"] != "completed" || check["conclusion"] != "failure" ||
				value.Int(check["job_id"]) <= 0 || value.Int(check["run_id"]) <= 0 || value.Int(check["attempt"]) <= 0 ||
				!value.Equal(check["job_attempt"], check["attempt"]) || !value.Text(check["link"]) {
				return nil, errors.New("failed job lacks an exact terminal current attempt")
			}
			jobs = append(jobs, check)
		default:
			return nil, errors.New("pending, cancelled, skipped, or unavailable checks remain")
		}
	}
	if len(jobs) == 0 || len(jobs) > 8 {
		return nil, errors.New("current failed job count is outside the verification bound")
	}
	return jobs, nil
}

func loadFailedFlakeJob(ctx context.Context, c *flakeCollector, check value.Map, pull github.Pull) (github.FlakeJob, error) {
	ref := flakeRunRef{Run: value.Int(check["run_id"]), Attempt: value.Int(check["attempt"]), Job: value.Int(check["job_id"])}
	job, err := c.job(ctx, ref)
	if err != nil || job.Head != pull.Head || !strings.EqualFold(job.HeadRepository, pull.HeadRepository) || job.Job != check["name"] || !value.Equal(job.WorkflowID, check["workflow"]) || job.Conclusion != "failure" {
		return github.FlakeJob{}, errors.Join(err, errors.New("named test log job differs from current failed CI check"))
	}
	return job, nil
}

func (r *Runtime) verifyRoundFlakes(ctx context.Context, p github.Pull, snapshot value.Map) (value.Map, error) {
	exceptions, err := r.Engine.Config.CIExceptions(r.Repository)
	if err != nil {
		return nil, err
	}
	return r.classifyRound(ctx, p, snapshot, exceptions, nil)
}

func (r *Runtime) classifyRound(ctx context.Context, p github.Pull, snapshot, exceptions value.Map, request *Request) (value.Map, error) {
	configured := len(value.List(exceptions["entries"])) > 0
	store, err := r.decisionStore()
	if err != nil {
		return nil, err
	}
	records, err := store.CurrentFlakes(r.PR)
	if err != nil {
		return nil, err
	}
	records = slices.DeleteFunc(records, func(k decisions.Knowledge) bool { return !supportedFlakeScope(k) })
	if len(records) == 0 && !configured {
		return nil, nil
	}
	jobs, err := flakeRoundJobs(snapshot)
	if err != nil {
		return nil, err
	}
	matchingCheck := func(check value.Map) bool {
		return slices.ContainsFunc(records, func(k decisions.Knowledge) bool {
			proof := k.Flake.Evidence
			return proof.Job == check["name"] && value.Equal(proof.WorkflowID, check["workflow"]) &&
				(len(proof.Revisions) == 0 || slices.Contains(proof.Revisions, p.Head))
		})
	}
	if !configured && !slices.ContainsFunc(jobs, matchingCheck) {
		return nil, nil
	}
	c, err := newFlakeCollector(r.API, r.Repository, flakeMaxJobReads)
	if err != nil {
		return nil, err
	}
	catalog, err := store.Read("")
	if err != nil {
		return nil, err
	}
	checkedAt := c.now.Format(time.RFC3339Nano)
	evidence, entries, receipts := []any{}, []any{}, []any{}
	unresolved := []any{}
	// Retry authorization uses only managed proofs. Interactive observation
	// may also discover unregistered failures alongside configured exceptions.
	discover := configured && request != nil
	observations := []any{}
	var registry ci.Registry
	if request != nil {
		registry, err = ci.OpenRegistry(r.Locations, r.Directory, r.Repository)
		if err != nil {
			return nil, err
		}
	}
	for _, check := range jobs {
		if err := ci.Phase(ctx, "failed job"); err != nil {
			return nil, err
		}
		candidate := func(workflow string) bool {
			return slices.ContainsFunc(value.List(exceptions["entries"]), func(raw any) bool {
				m := value.Obj(raw)
				return (m["job"] == nil || m["job"] == check["name"]) && (workflow == "" || m["workflow"] == workflow)
			})
		}
		if !discover && !candidate("") && !matchingCheck(check) {
			continue // The classifier will reject this uncovered job.
		}
		call := ctx
		var sources value.Map
		if request != nil {
			call, sources = registry.TrackCheck(ctx, p.Head, check)
		}
		record := func(job github.FlakeJob, steps []any) {
			if sources == nil {
				sources = value.Map{}
			}
			sources["link"], sources["run_id"], sources["attempt"], sources["job_id"] = check["link"], job.Run, job.Attempt, job.JobID
			sources["workflow"], sources["job"], sources["status"], sources["conclusion"] = job.Workflow, job.Job, "completed", job.Conclusion
			if steps != nil {
				sources["steps"] = steps
			}
			evidence = append(evidence, sources)
		}
		if candidate("") {
			job, err := github.AttemptJob(call, c.api, c.repo, value.Int(check["run_id"]), value.Int(check["attempt"]), value.Int(check["job_id"]))
			if err != nil || job.Head != p.Head || !strings.EqualFold(job.HeadRepository, p.HeadRepository) || job.Job != check["name"] || !value.Equal(job.WorkflowID, check["workflow"]) || job.Conclusion != "failure" {
				return nil, errors.Join(err, errors.New("exception job differs from failed check"))
			}
			if !discover && !candidate(job.Workflow) && !matchingCheck(check) {
				continue
			}
			if ci.Excepted(exceptions, "pipeline", value.Map{"workflow": job.Workflow, "job": job.Job}) {
				record(job, nil)
				continue
			}
		}
		job, err := loadFailedFlakeJob(call, c, check, p)
		if err != nil {
			return nil, err
		}
		steps := []any{}
		for _, step := range job.Steps {
			report, digest, err := c.namedTests(ctx, job, step, "")
			if err != nil {
				return nil, err
			}
			tests := []any{}
			for _, test := range report {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if test.Outcome != "fail" {
					continue
				}
				if len(receipts)+len(unresolved) >= 32 {
					return nil, errors.New("current named failures exceed the flake proof limit")
				}
				tests = append(tests, value.Map{"test": test.Test, "outcome": test.Outcome, "signature": test.Signature})
				if ci.Excepted(exceptions, "test", value.Map{"workflow": job.Workflow, "job": job.Job, "test": test.Test, "signature": test.Signature}) {
					continue
				}
				proof := flakeRunProof(job, step, digest)
				found, err := c.currentProof(ctx, store, catalog, records, job, proof, test)
				if err != nil {
					if !errors.Is(err, errNoFlakeProof) {
						// Never use registry discovery to override stale or withdrawn evidence.
						discover = false
					} else if discover {
						observations = append(observations, value.Map{"test": test.Test, "outcome": "fail", "signature": test.Signature, "workflow": job.Workflow, "job": job.Job, "evidence": value.Clone(proof)})
					}
					unresolved = append(unresolved, value.Map{"test": test.Test, "reason": err.Error()})
					continue
				}
				receipts = append(receipts, found)
				entries = append(entries, value.Map{"workflow": job.Workflow, "job": job.Job, "test": test.Test,
					"signature": test.Signature, "active": true, "issue_state": "open", "checked_at": checkedAt,
					"proof": value.MustDigest(found), "issue_url": found["issue_url"]})
			}
			steps = append(steps, value.Map{"number": step.Number, "status": "completed", "conclusion": "failure",
				"report": value.Map{"tests": tests, "complete": true}})
		}
		record(job, steps)
	}
	if len(evidence) == 0 {
		return nil, nil
	}
	if err := ci.Phase(ctx, "failure policy"); err != nil {
		return nil, err
	}
	source := value.Map{"repo": r.Repository, "head": p.Head, "checks": evidence}
	current := value.Map{"checked_at": checkedAt, "entries": entries}
	decision := ci.Evaluate(snapshot, source, current, r.Repository, exceptions)
	decision["flake_checks"] = value.Map{"verified_at": checkedAt, "reverified": receipts, "unresolved": unresolved}
	if discover && len(observations) > 0 && decision["result"] == "failure" {
		if err = registry.Save(ctx, historyObservations(r.Repository, observations)); err != nil {
			return nil, err
		}
		settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.flakeOptions)
		if err != nil {
			return nil, err
		}
		combined, err := registry.ClassifyPR(ctx, c.api, snapshot, source, settings.Options, exceptions, current)
		if err != nil {
			return nil, err
		}
		if combined != nil {
			live, err := r.Engine.Config.CIExceptions(r.Repository)
			if err != nil || live["fingerprint"] != exceptions["fingerprint"] {
				return nil, errors.Join(err, errors.New("CI exceptions changed during registry refresh"))
			}
			combined["flake_checks"] = value.Map{"source": "registry", "verified_at": combined["verified_at"], "reverified": receipts, "managed_verified_at": checkedAt}
			return combined, nil
		}
	}
	if decision["result"] == "known_flakes" {
		decision["summary"] = "CI failed; every failed named test has current flake evidence"
		// The intent digest is stable across two live verification passes.
		// Observation time is reported separately and never grants authority.
		keys := make([]string, len(receipts))
		for i, receipt := range receipts {
			keys[i] = value.MustDigest(receipt)
		}
		slices.Sort(keys)
		decision["flake_rerun_proof"] = value.MustDigest(value.Map{"head": p.Head, "receipts": keys})
	}
	return decision, nil
}

var errNoFlakeProof = errors.New("no exact test, signature, workflow and job proof")

func (c *flakeCollector) currentProof(ctx context.Context, store *decisions.Store, catalog decisions.Catalog, records []decisions.Knowledge, job github.FlakeJob, current decisions.FlakeRun, test ci.NamedTest) (value.Map, error) {
	var diagnostic error
	var receipt value.Map
	issueReads := 0
	for _, k := range records {
		f := k.Flake.Evidence
		if f.Workflow != job.Workflow || f.WorkflowID != job.WorkflowID || f.Job != job.Job || k.Flake.Test != test.Test || f.Signature != test.Signature {
			continue
		}
		issueReads++
		if issueReads > 16 {
			return nil, errors.New("matching flake declarations exceed live verification bound")
		}
		issue := c.issue(ctx, f.Issue)
		if issue.err != nil {
			diagnostic = issue.err
			continue
		}
		// Withdrawals use the scope in the live declaration. A previous
		// positive receipt's age or scope cannot suppress a withdrawal.
		for _, d := range issue.declarations {
			if d.Flaky != nil && !*d.Flaky && flakeMaintainer(issue.data) &&
				d.Workflow == f.Workflow && d.Job == f.Job && d.Test == test.Test && d.Signature == test.Signature {
				contra := *f
				contra.Revisions, contra.Version = d.Revisions, d.Version
				if err := contra.Validate(); err == nil {
					if _, err := c.applies(ctx, contra, job.HeadRepository, job.Head); err == nil {
						return nil, errors.New("applicable maintainer declaration explicitly withdraws this flake")
					}
				}
			}
		}
		until, _ := time.Parse(time.RFC3339, k.Freshness.ValidUntil)
		from, _ := time.Parse(time.RFC3339, k.Freshness.ObservedAt)
		if !c.now.Before(until) || c.now.Before(from) {
			diagnostic = fmt.Errorf("%s has expired or invalid freshness; refresh flake evidence", k.ID)
			continue
		}
		scope, err := c.applies(ctx, *f, job.HeadRepository, job.Head)
		if err != nil {
			diagnostic = err
			continue
		}
		digest := value.MustDigest(issue.data)
		if !slices.ContainsFunc(k.Sources, func(ref string) bool {
			s := catalog.Sources[ref]
			return !s.Stale && s.ReplacedBy == "" && s.Endpoint == c.issueEndpoint(f.Issue) && s.SHA256 == digest && store.VerifyOriginalSource(s) == nil
		}) {
			diagnostic = errors.New("linked issue changed; refresh flake evidence")
			continue
		}
		for _, d := range issue.declarations {
			if d.Workflow != f.Workflow || d.Job != f.Job || d.Test != test.Test || d.Signature != test.Signature {
				continue
			}
			fresh, err := c.prove(ctx, f.Issue, d, issue.data)
			if err != nil || value.MustDigest(fresh) != value.MustDigest(f) {
				diagnostic = errors.Join(err, errors.New("supporting issue or attempt changed; refresh flake evidence"))
				continue
			}
			if receipt == nil {
				receipt = value.Map{"knowledge": k.ID, "revision": k.Revision, "issue_url": issue.data["html_url"],
					"issue_sha256": digest, "scope": scope, "workflow": job.Workflow, "workflow_id": job.WorkflowID, "job": job.Job,
					"test": test.Test, "signature": test.Signature, "current": current, "support": fresh}
			}
		}
	}
	if receipt != nil {
		return receipt, nil
	}
	if diagnostic == nil {
		diagnostic = errNoFlakeProof
	}
	return nil, diagnostic
}
