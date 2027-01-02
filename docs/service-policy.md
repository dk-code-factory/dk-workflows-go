# Operator policy

The service policy limits authority for a service job. Interactive workflows
keep their existing configuration. A service job also needs the original
workflow permissions, evidence, user decisions and applicable GitHub access.
A policy grant alone cannot publish anything.

Use an operator-controlled absolute path outside all checkouts and Git
directories. Keep its parent directories private and replace the file
atomically. The loader accepts a regular UTF-8 JSON file up to 1 MiB with no
group or world write access. Missing, malformed, symlinked or newer policies
block work. Supply the path in trusted process configuration. Job payloads,
model results and repository files cannot select it.

```json
{
  "version": 1,
  "repositories": {
    "scylladb/alternator-client-*": {
      "profile": "observe"
    },
    "scylladb/alternator-client-golang": {
      "profile": "developer",
      "intake": {"issues": "labeled", "issue_label": "bot:implement"},
      "validation": {"mode": "isolated_and_ci"},
      "permissions": {"approve_prs": false, "approve_fork_ci": false},
      "merge": {"mode": "owner_approval", "method": "repository_default"},
      "releases": {"mode": "prepare"}
    }
  }
}
```

This example illustrates an opt-in exception. Begin deployment with every
repository on `observe`. Use lowercase owner and repository names. The exact
entry wins, followed by the longest matching repository prefix with a
trailing star. Each entry starts with its own preset. No match denies work.
An invalid entry anywhere invalidates the file.

For [observation without scheduling jobs](github-app.md#seven-client-observation-trial),
use the exact [seven-client example](../examples/alternator-observe.json).
The wildcard example above grants extra permissions to one client.

| Profile | Initial scope |
| --- | --- |
| observe | Explicit requests and observation of incoming and owned PRs. No mutations. |
| assisted | Explicit requests, local edits, validation, commit preparation, pushes and draft creation. |
| developer | Assisted capabilities plus PR intake, labeled issues, improvement proposals, issue creation and edits, PR edits, readiness, feedback replies and resolution, review requests and posting, CI reruns and repair, conflict resolution, merge monitoring, owner-approved merges and release preparation. |
| autonomous | Developer capabilities plus improvement initiation and backlog management. |

All presets allow individual overrides. PR approval, fork CI approval,
suggestion dismissal and release publication require separate opt-in.

* Intake switches are `requested`, `incoming_prs`, `owned_prs`,
  `propose_improvements` and `initiate_improvements`. Set `issues` to
  `disabled`, `labeled` or `all`. The default exact `issue_label` is
  `bot:implement`. Controllers supply verified labels.
* Permission switches are `generate_draft`, `create_issues`, `edit_issues`, `edit_code`,
  `prepare_commits`, `push_commits`, `create_prs`, `edit_pr`, `mark_ready`,
  `respond_to_feedback`, `resolve_threads`, `dismiss_suggestions`,
  `request_reviews`, `post_review`, `approve_prs`, `approve_fork_ci`,
  `rerun_ci`, `repair_ci`, `resolve_conflicts`, `manage_backlog`,
  `monitor_merges` and `validate`.
* Validation modes are `ci_only` (also accepted as `ci`), `isolated` and `isolated_and_ci` (default).
  Local service validation requires the [isolated executor](isolation.md).
* Merge modes are `disabled`, `explicit`, `owner_approval` and
  `repository_rules`. Methods are `repository_default`, `merge`, `squash`
  and `rebase`. Automatic routes also require the selected workflow to enable
  merging. See [merge gates](pr-management.md#service-merge-gates).
* Release modes are `disabled`, `prepare`, `explicit` and `automatic`.
  Publication requires the corresponding release controller and authorization.

The manager retains the effective policy digest and repository with the job.
On restart it requires a matching service binding. Each selected stage,
SDK callback, guarded source action and new journal dispatch rechecks the
policy. Changes in either direction block stale work until readmission.
Reconcile uncertain effects before starting replacement work. Readback can
still recover an existing publication receipt after revocation.

## Attempt budgets and provider controls

The optional top-level `limits` applies across repositories. Each repository
can add a daily allowance and a lifetime allowance per workflow. For example

```json
{
  "version": 1,
  "limits": {
    "daily_attempts": 120,
    "provider_concurrency": 2,
    "consecutive_failures": 3,
    "cooldown_seconds": 300
  },
  "repositories": {
    "o/client-*": {
      "profile": "developer",
      "limits": {"daily_attempts": 40, "workflow_attempts": 12}
    }
  }
}
```

These are example values. Choose operational limits using measured cost and
duration. A missing allowance leaves that scope uncapped. Zero attempts
denies new calls. The first two daily counters reset at UTC midnight.
A workflow's allowance never resets on restart or date rollover. One attempt
means one SDK worker invocation, including failed setup after reservation,
cancellation or missing terminal evidence. An invocation can contain multiple
turns. Attempt limits do not bound token use or the provider invoice.

The scheduler reserves each attempt transactionally before starting the SDK.
Provider capacity is independent for Codex and Claude. Busy workers wait for
a slot and can be canceled. A sequence of failed provider calls opens the
provider circuit for the configured duration. Configure both failure count
and cooldown or neither. New attempts during cooldown are denied. Each
provider's UTC-day outcomes appear in `service report`. Restart changes
unfinished reservations to unknown and retains the spend. Existing workflow
claims and unresolved publications still require reconciliation. Changing
limits changes the admission digest.

## Operator stops

Run `service maintenance` to prevent new jobs, claims and scans while active
work drains. Run `service emergency` to additionally cancel ongoing workflows
and deny further provider starts and guarded mutations. An already dispatched
effect can still complete. Reconcile it before continuing. Both stop modes
survive daemon restart. Inspect `service status` and `service report`. Once
there are no running jobs, `service reset-stop` returns to paused mode.
Use `service resume` only when ready for dispatch. The corresponding private
MCP operations are `service_maintenance`, `service_emergency`,
`service_reset-stop` and `service_resume`.

### Prepublication issue review

For polled issues the service checks `edit_code` and `validate` before
implementation. Each candidate needs owned changes and an independent
read-only review against the investigation criteria. The reviewer must
identify distinct regression test files among the owned regular files.
For the seven Alternator clients the controller compares the file contents
with the original Git tree and the reviewed snapshot. It lists candidates
using each client's test locations and declaration syntax and repeats
these checks when verifying the review receipt. A deletion, mode-only
change or documentation example cannot supply a test file. A new test
framework may need a corresponding change to the client rules.

The candidate list is a source filter. The reviewer judges whether a test
actually exercises the defect. Only validation results establish execution.
If no candidate covers the defect, report a finding for the repair round.

The controller runs selected local tests or the registered suite when the
accepted profile permits local execution. CI-only work carries pending CI
through draft preparation. It still requires validation on the published
revision. A verified failing process or actionable review findings allow
another implementation attempt. Infrastructure errors stop the round.

Set `validation.issue_repairs` to an integer from 0 through 5 per repository.
The default is two repairs after the initial implementation. Zero requires
the first candidate to pass. Provider limits apply throughout. The service
retains rounds across restarts and checks the reviewed workspace snapshot
and native results again before publication.

### Post-merge monitoring

The service polls up to 16 outstanding merges per repository per scan,
starting with the least recently checked. `monitor_merges` enables observation.
The original job's status includes the check result, evidence digest and
any corrective job ID under `handoff.post_merge`. Absent checks, unfinished
attempts and canceled validation stay pending. Success closes observation.

Set `permissions.repair_regressions` to true to allow one corrective
development job per failing merge. This switch defaults to false. Editing,
validation, commit preparation, generated drafts, pushes and PR creation must
also be enabled. The job investigates causality and requests regression tests.
The service rechecks the merged revision, target branch and failing result
before dispatch and initial publication. A successful rerun or changed target
blocks stale publication. Repair still uses workflow budgets and review gates.
The schema 10 upgrade keeps merge observations and the corrective job link
in the scheduler database.
