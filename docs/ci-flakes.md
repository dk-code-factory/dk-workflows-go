# Evidence-backed CI flakes

Use `dk-ci-flakes` to inspect current failures, collect open issue declarations
and read saved flake evidence. It uses the checkout's GitHub repository and
calls only read endpoints. Use the base repository for PRs from forks.

| Structured input | Result |
| --- | --- |
| `{"flakes":{"mode":"inspect"}}` with a canonical PR | Read the exact current failed Actions attempt and return complete named failures with their signature, workflow, job, run, attempt and revision. |
| `{"flakes":{"mode":"discover","issues":[42]}}` | Re-read the selected open issues and their supporting attempts, then append valid records or report incomplete evidence. |
| `{"flakes":{"mode":"discover"}}` | Scan recent open issues for declarations, within configured lookback, issue and run limits. Only referenced attempts are inspected. |
| `{"flakes":{"mode":"status"}}` | Read the first page of saved evidence without GitHub calls. Use `flakes.offset` with the returned offset for subsequent pages. |

## Managed registry requests

Use `inputs.flakes.mode` set to `registry` for the same discovery and
inspection operations as `ci flakes`. For example, to request a bounded
history and issue scan, pass this input to `dk-ci-flakes`.

```json
{"flakes":{"mode":"registry","action":"discover"}}
```

Set `lookback_days`, `max_runs` and `max_issues` in the workflow options.
Supply `flakes.targets` to narrow discovery. Each target requires the
exact workflow, job, test and signature. The `show` action requires one
target in this array. Use `list` or `sync` to refresh links and `status`
for saved evidence without network reads.

Read `result.report.registry`. Compact pages default to 20 entries. Pass
`offset` and `limit` inside `flakes` for subsequent pages. Set `compact`
to false to inspect original proof details. Full `list` and `show`
requests also accept `history` set to true. A completed scan grants no
permission to waive failures, post issues or retry jobs.

## Declare known flaky tests

Use the exact test name, signature and attempt fields from `inspect`. An issue
can contain more than one fenced declaration when each names a distinct
workflow, job, test and signature. This example uses an illustrative signature
and attempt.

````md
```dk-flaky
{
  "workflow": ".github/workflows/ci.yml",
  "job": "linux test",
  "test": "example.org/project/cache::TestQuery/timeout",
  "signature": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  "version": {"path":"VERSION","values":["2.4.0","2.4.1"]},
  "flaky": true,
  "failure": {"run":123456,"attempt":1,"job":234567}
}
```
````

Provide full affected Git commit SHAs in `revisions`, a repository version file
and exact affected values in `version`, or both. If both appear, both must
match. Go reads the version file at the immutable source SHA. A missing file,
unknown version, incomplete log or ambiguous match leaves the failure
unverified. An applicable explicit `"flaky": false` declaration from a
maintainer withdraws the known-flake classification.

An affirmative declaration requires an issue author GitHub identifies as a
repository owner, member or collaborator. Alternatively supply a `pass`
reference with the same run, attempt and job fields. It must identify a later,
different job that ran the same named test and passed at the same commit.
An aggregate successful job and a skipped test provide no pass evidence.

Supported isolated reports include Go JSON events, JUnit XML, verbose pytest
and Jest JSON or default text. The Jest text reporter supplies only named
failures. Pytest aggregate counts never establish a pass for an individual
test. JUnit descendant counts must match. The collector also recognizes
direct Actions `go test -json` steps and this repository's `ci-go-tests.py`
shard artifacts. For shard artifacts, the completed Actions step, artifact name,
GitHub digest and command manifest must agree on the run, attempt, shard and
exclusive test failure. Compound shell commands, incomplete output, aggregate
failures and unrecognized reports leave the failure unverified. The signature hashes the named test's diagnostic output after
removing the Go test harness's progress and duration summaries.

## Revalidation and reruns

Saved records retain the original issue, exact supporting execution references,
source digests and freshness. When a current failed job matches a registered
context, Go re-reads the open issue, exact supporting attempt logs, source
scope and current named failure. A changed issue or supporting log requires
discovery again. Closed issues, changed test signatures or versions, and
unavailable evidence leave CI incomplete. Decisions and publication
authorization do not come from issue or log text.

CI uses saved evidence with one repository-wide clause whose version values
match the issue-backed version scope. The same scope check applies to records
that lead CI to a linked withdrawal. A PR overlay applies only to its own PR.
Records with other scope selectors or merge ancestry remain available in
knowledge history. Run `discover` again to reverify the issue and save a new
revision in the supported CI scope.

When every failed named test is verified, the CI result is still failed. An
authorized managed fix workflow can reserve one rerun using its existing
round allowance and publication journal. Go verifies the same proof just
before dispatch. After an uncertain send, continue the original workflow so
Go observes the run attempt without sending again. The new attempt and every
required check must pass before CI supplies completion or readiness evidence.
Missing, cancelled, skipped required and unavailable checks never pass via
flake classification.

## Configured exceptions and retries

The repository CI exception file replaces the user file, including when the
repository list is empty. Classification rechecks both files and the Actions
attempt before returning a result. The dk-ci setting
`classification_timeout_seconds` bounds this lookup.

A pipeline exception names the exact workflow path and optionally a job.
It needs current job metadata. A test exception also needs the job, the
exact test name, a complete test report and any configured signature.
Every failure must be covered. A standalone observation can finish with
`accepted_exceptions`, `raw_result: failure` and `ready: false`. Inspect the
reason, source and fingerprint in the exception receipts. Required checks
still have to pass. Fork runs have separate [approval rules](fork-ci-approval.md).

A failed round can include configured exceptions, managed flake proofs
and registry links. The observer searches only for uncovered named tests
and refreshes the linked issues. A stale or withdrawn managed proof
blocks this fallback. If the exception policy changes during discovery,
discard the decision and observe the new policy. A combined result keeps
each failure’s evidence and grants no rerun permission.

An infrastructure retry needs a diagnosis for each failed job with its log
reference and a reason the failure is transient and unrelated to the PR.
The controller supplies the Git diff and commit series, then checks the
capture again before dispatch. A missing diff or a patch over 128 KiB
blocks this retry path. When several workflows qualify, each round retries
one workflow, preferring the lowest attempt number and then the lowest
run ID. The controller observes all checks again and reassesses remaining
failures before spending another retry.
The owning fix policy can lower `ci_reruns_per_head` or
`ci_repairs_per_cycle` to zero. Resuming the request preserves consumed
attempts and the lowest retained limits. The managed repair loop also
retains its overall ceiling of three rounds or fewer across heads.

## Classification deadlines

Each terminal CI observation gets one `classification_timeout_seconds` budget
(default 60 seconds) for evidence reads, parsing, policy evaluation and
revalidation. A shorter caller deadline wins. A late result cannot justify
an exception or rerun. The failure report retains the evidence blocker.

After optional same-head learning, the observer reads the successful
checks and PR identity again within that budget. A replaced check or
changed target blocks success. A new PR head yields `head_changed` and
the observed SHA. A failed final read cannot initiate a repair of a
previously successful job.

Standalone inspection and discovery each use one minute. A managed rerun
checks its evidence again before dispatch, allowing 45 seconds for known
flakes or one minute for infrastructure diagnosis. These limits do not reset
the retained observation window for pending checks.

## Read-only CI observation

```sh
dk-workflows ci wait --pr 12 --repo github.com/owner/repository --head "$sha"
dk-workflows ci wait --pr "$url" --head "$sha" --retry-denied
```

Use the full lowercase commit SHA. Numeric PRs use the explicit repository,
then `GH_REPO` or the checkout origin. GitHub metadata must confirm the same
PR. Number and URL forms share a private lock and observation history.
Progress is JSON on stderr. The final observation is JSON on stdout.
Exit 0 indicates an accepted observation. A standalone success with skipped
checks carries `ready: false`. Managed readiness still requires passing checks. Exit 1 indicates a terminal
result such as failure, timeout, absent checks or a changed head. Exit 2
indicates a command error, such as an invalid SHA or an unavailable
observation. In that case there is no final stdout result. Read the JSON
error on stderr. The global `--diagnostics-json` flag selects the standard
diagnostic format instead. This command only observes. A classified exception or known flake grants no merge permission.

After a denied read, restore access before using `--retry-denied`. Retrying
keeps the original deadline. To observe a newly verified attempt, pass
`--rerun-operation` with its private journal path. A reused receipt cannot
restart the window or drop previously observed sibling checks.

Use `--options` for local dk-ci settings. Explicit `--timeout`, `--interval`,
`--no-checks-grace`, `--classification-timeout`, and `--pending-extension`
values are seconds. Set `--max-pending-extensions` to zero or one.

Use `dk-workflows ci exceptions --scope effective` to inspect the current
selection and source fingerprints. Use `--scope user` or `--scope repo` to
inspect one layer. An empty repository file overrides user exceptions.
Only an absent file inherits them. Upstream exceptions never apply.

## Actions history

Use the following input with `dk-ci-flakes` to inspect completed attempts
independently of issue declarations. Omit all three filters for the recent
repository history, or specify the workflow alone or with a job.

```json
{"flakes":{"mode":"history","workflow":".github/workflows/test.yml","job":"test","test":"fixture::TestIntermittent"}}
```

History uses `lookback_days` (1–365) and `max_runs` (1–100). It reads at
most 200 attempts and 200 jobs per scan, with room for 4,096 named outcomes
and 100 missing evidence records. It reserves the final five seconds of
the one-minute budget for the report. Check `limited` and `missing_count`
before drawing conclusions. The response previews 20 items per list.
The private `evidence_file` contains the full collected lists, revision,
run, attempt, job and step identities, source and log digests. Each
`attempt_sources` entry points to private metadata and the downloaded
Actions archive when available. An interrupted scan reports its partial
evidence path in the error. The report grants no waiver or rerun permission.

Repeated history scans reread live run metadata and job inventories. The
reader can reuse complete, private, digest-checked named outcomes for the
same repository, workflow, revision, attempt, selected jobs and parser
version. Changing the test name within those jobs reuses the verified job
reports. The scan returns only matching tests and adds only those tests
to the registry. Older caches scoped to a single test require a fresh
download on first use.
Each cache hit requires matching metadata and archive digests under
`attempts/sources`. A source file must be a private regular file.
Incomplete records, changed inputs, corrupt files and separately expiring
shard artifacts require fresh collection. `cached_attempts` counts hits.
`cache_write_errors` counts failures to retain optional cache entries.
A cached result is never used for current PR classification or rerun approval.

## Repository registry

History also appends deduplicated named observations to the repository's
private `flaky-tests.json` under the legacy runs root. Use
`{"flakes":{"mode":"sync","issues":[42]}}` to check a candidate issue and
refresh previously linked issues. Omit `issues` to refresh links alone.
The response previews 20 entries and points to the registry. Keep this
file private because it retains issue snapshots and status history.

An exact structured declaration or affirmative quoted context can establish
an explicit link. An exact but uncertain match needs a later named pass on
the same commit from a distinct job attempt. Partial context stays a
candidate. Closed or unavailable issues lose active status. This historical
registry cannot independently authorize a rerun, waive a check or establish
merge readiness.

## Registry CLI

```sh
dk-workflows ci flakes status --repo github.com/o/r --compact --offset 0 --limit 20
dk-workflows ci flakes list --repo github.com/o/r --history
dk-workflows ci flakes sync --repo github.com/o/r
dk-workflows ci flakes discover --repo github.com/o/r --days 30 --max-runs 20 --max-issues 100
dk-workflows ci flakes show --repo github.com/o/r --workflow .github/workflows/test.yml --job test --test 'fixture::TestIntermittent' --signature "$signature" --history
```

Only `status` is offline. A saved entry can be stale. The other commands
refresh linked issues directly. Discovery reads open issues and completed
Actions runs. Supply `--targets FILE` to restrict discovery to a JSON list
of exact workflow, job, test and signature objects. Active targets skip
history collection. Check `missing`, `limits_reached` and the verification
report before relying on the scan. The evidence files contain private
per-workflow observations. All targeted workflows share `max_runs`.
The `limits` object includes the maximum archive and step log sizes
in bytes. Open `evidence_file` for the saved discovery report,
`issues_file` for the issue listing, and each item in `evidence_files`
for a workflow scan. Each scan links to the original Actions response
through `runs_file`. An incomplete issue listing can still yield fresh
verification of previously linked issues.

Use `--compact` to page through linked entries and unique unlinked failures
without proof history. `next_offset` is null on the last page. For a full
report use `list --history` or `show --history` without compact output.

## Learning during CI observation

When no structured decision applies, the observer reads completed Actions
jobs linked by the PR checks. It saves complete named failures and refreshes
linked issues. It searches open issues only when every remaining blocker is
a named failure without verified issue evidence. The query quotes the test
name and is restricted to this repository. Use `ci wait --flake-options FILE`
with a JSON object such as `{"max_issues":20}` to bound searches and results
(default 500). The observer never enumerates repository run history.

Use `ci wait --no-discovery` to refresh previously linked issues without
searching for new ones. This leaves new searches available for a later run.

For a failed round, inspect `classification` for the time budget, elapsed
time, last phase and timeout status. If classification times out, the
failure report keeps the blockers observed so far and any available
`evidence_file`, `targets_file`, discovery status and issue errors.
A late result cannot authorize a rerun.

Current failure classification saves private evidence in `flake-evidence`
beside the repository registry. The report includes completed checks and
the interrupted check. Each `source_file` contains attempt metadata and
the job inventory. Each `archive_file` holds the original bounded Actions
log ZIP (up to 1 MiB) when downloaded. These archives can contain logs
from other jobs in the attempt. Treat their contents as sensitive,
untrusted input. Never publish them or extract them into the checkout.
The directory must be private and cannot be a symbolic link. Files use
mode 0600. Historical scans and targeted follow-ups use the same file permissions
for originals under their private history directory. A scan can retain
up to 200 bounded archives. Identical downloads share a digest path.

The `discovery` report includes the search fingerprint, target count,
query count, number of unique open issues, limits and private evidence
paths. If `limits_reached` includes `open_issues`, the search used its
query or result allowance. Check `missing` before treating an empty
search as evidence. A failed lookup leaves CI unaccepted.

The private registry records the search claim before the first request.
If recording the final status takes longer than the separate 100 ms
allowance, the report includes `registry_status: pending` and the error.
The original claim still prevents a duplicate search.
Repeated attempts with the same head, failures and exception policy reuse the claim, including
after interruption. Use explicit discovery to investigate missing evidence.
Successful checks can supply later passes for previously failing steps on
the same head. This optional collection uses up to half the remaining
classification time. Missing logs cannot fail a successful check.

Registry evidence can explain a red check in standalone output. A managed
rerun still requires separate proof and permission. Readiness still requires
successful current checks.

The optional `learning` report lists observed attempts, their live source
digests and any missing evidence. A `source_file` points to a private
normalized report. The observer checks the latest run and job inventory
before reusing a report. If a formerly failing step is absent, the observer
fetches that attempt again and records any remaining missing step numbers.

## Inspect failed workflows

Save the JSON output from a failing standalone `ci wait` in a private
directory. Inspect the same PR and head with the following command.

```sh
dk-workflows ci retry inspect --pr "$pr" --head "$head" --decision "$private/decision.json"
```

The report includes the PR file summary, diagnosis instructions, failed
jobs for each workflow and private evidence paths. The capture binds the
complete file response, including patch data. Use the listed diff command
to review the actual changes. Inspect archives as untrusted data. Each
archive is limited to 1 MiB. An incomplete attempt or missing archive is a
blocker for that workflow. A changed PR or changed checks invalidate the
inspection. The command uses read-only GitHub requests and leaves CI failed.

## Prepare retry operations

```sh
dk-workflows ci retry prepare --pr "$pr" --head "$head" --decision "$private/decision.json" --diagnosis "$private/diagnosis.json" --automatic-limit 2
```

A native diagnosis must repeat the inspection's `capture` and supply a
`runs` array. Include each `run_id`, `attempt` and all failed `jobs`.
Each job needs its `job_id`, a `reason`, a `change_comparison` against
the PR diff, and a `verdict` of `unrelated`, `caused_by_pr` or `ambiguous`.
Only workflows with every failed job classified as unrelated and
`retryable: true` qualify. Each such job must cite a `log_evidence` array
of exact `member` and `excerpt` pairs from that job's archived logs.

Preparation rechecks the inspection and writes private journal operations.
The default ceiling is three automatic retries per PR head. A lower
ceiling on a retained intent persists across sessions. Zero disables new
automatic retries. Preparation sends no retry and leaves CI unsatisfied.

For an explicit request to retry one failed workflow, add
`--user-retry "$private/request.json"` to the prepare command. Supply the
full observed head, run ID, attempt and original user direction.

```json
{
  "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "run_id": 12345,
  "attempt": 2,
  "user_retry": {
    "request_id": "original-request-17",
    "authorization": "Retry the failed Validate workflow once",
    "source": "User message 17"
  }
}
```

This prepares only the selected eligible failure, including when the
automatic limit is zero. It still requires a current diagnosis. Reuse the
same request and operation after interruption. The same request ID cannot
move to a different attempt or head for that workflow. Separate requested
workflows require separate selections. Refreshing a prepared automatic
operation retains its earlier evidence and charge. A new explicit retry
consumes no automatic slot and cannot increase the retained ceiling.

## Publish or reconcile one prepared retry

Only use the publish command for an authorized retry of the exact operation.
It checks the original evidence, current failed jobs, PR changes, behavior,
remaining allowance, repository write access and the fix owner's write policy.
Use the same upstream selection as preparation.

```sh
dk-workflows ci retry publish --pr "$pr" --head "$head" --operation "$operation" --authorize-retry
dk-workflows ci retry reconcile --pr "$pr" --head "$head" --operation "$operation"
```

Reconciliation is read-only on GitHub. It requires exactly the next attempt
on the original head. If the outcome remains unknown, preserve the pending
operation. Never repeat the request manually. Use the verified operation
with `ci wait --rerun-operation` to observe actual CI results.

## Managed CI observation

For a managed `dk-ci` invocation, put the wait settings in the workflow
options. Pass flake settings separately in `inputs.flake_options`, for
example `{"max_issues":25}`. Set `inputs.retry_denied` to true only after
restoring access. To follow a previously published retry, set
`inputs.rerun_operation` to its private journal path. The observer checks
the verified receipt against the current PR, head, run and successor
attempt. Reopening that observation preserves its deadline. These inputs
grant no permission to dispatch a retry or edit the PR.
