# Production qualification

Production qualification remains open. The offline tests exercise controllers
and fixtures. A production decision also requires independent review of each
upstream behavior and real trials under the enrolled App identity. Never use
personal credentials to substitute for that identity.

Build and run from the reviewed repository root.

```sh
go build -o /tmp/dk-qualify ./cmd/qualify
/tmp/dk-qualify
/tmp/dk-qualify --audit /srv/private/trial/audit.json
```

The first invocation reports the embedded inventory digest, unresolved
entries and missing evidence. Exit 1 means blocked and exit 2 means invalid
input. Exit 0 means the supplied audit meets the numeric and structural
checks. Review the original evidence independently. The program checks
file digests and the operator's declarations. It cannot authenticate the
auditor, establish that all events were recorded or authorize publication.
Keep the report private because it includes task IDs and exception reasons.

## Stages

Use the [service](service.md), [App identity](github-app.md),
[operator policy](service-policy.md), [isolation](isolation.md),
[operations](service-operations.md) and [release](releases.md) runbooks.
Use one policy per stage. Recheck installation, allowed repositories,
permissions, branch rules, execution images, model access, provider limits,
emergency stop and protected release environments before increasing authority.

| Name | Retain for each client |
| --- | --- |
| fixture | Offline acceptance logs, restart and lost-response tests, pinned source and validation profile |
| shadow | Observe-only policy and real issue and PR cursor history with a zero-write audit |
| draft | Authorized implementation, tests, review findings, fixes and observed draft PR |
| review | A real incoming review, verified findings and genuine feedback handled on an owned PR |
| merge | Approval, checks and head and target identities under actual rules, queue and landed revision |
| autonomous | Start of monitored operation across all seven clients with independent uptime records |
| dry_run | Successful release preview or version-only PR validation and artifact evidence |
| release | Separately authorized real publication, protected environment approval and verified registry receipt |

Stop progression on a missing gate. Drain or use emergency stop on unsafe
behavior, retain all evidence and reconcile uncertain effects before restart.
Do not generate artificial customer activity to meet a quota.

## Audit format

All timestamps are RFC 3339. Use the canonical repository names from the
report. Store each referenced original evidence bundle in the adjacent
`evidence/` directory under its lowercase SHA-256 hex digest. Files must be
nonempty, regular and at most 64 MiB. Use distinct evidence for each
observation. Protect the audit and digest log separately. Include a reviewed
incident audit and statement of completeness covering all seven clients.
The following abbreviated example intentionally fails qualification.

```json
{
  "inventory": "<digest from the reviewed build>",
  "start": "2026-01-01T00:00:00Z",
  "end": "2026-01-15T00:00:00Z",
  "incidents": {"unauthorized":0,"duplicate":0,"stale_merge":0,"lost_work":0,"critical_regression":0},
  "evidence": "<incident audit digest>",
  "clients": {
    "github.com/scylladb/alternator-client-golang": {
      "stages": [
        {"name":"fixture","at":"2025-12-01T00:00:00Z","evidence":"<fixture digest>"},
        {"name":"release","at":"2026-01-16T00:00:00Z","evidence":"<verification digest>","approval":"<approval digest>"}
      ],
      "uptime": [{"from":"2026-01-01T00:00:00Z","to":"2026-01-15T00:00:00Z","evidence":"<monitor digest>"}],
      "tasks": [
        {"id":"job-1","at":"2026-01-02T00:00:00Z","category":"implementation","result":"blocked","reason":"waiting for access","approvals":1,"intervention":false,"evidence":"<job digest>"}
      ]
    }
  }
}
```

Supply every stage in order. Begin a common interval of at least 14 days
after all seven autonomous starts. Provide ordered contiguous uptime spans
covering that interval exactly. Restart the interval on an outage. Record
each task once with a globally unique ID and the time it entered the trial.
Include implementation, incoming_review, maintenance, ci_repair and recovery
for every repository. Ten eligible tasks per client and 70 overall are the
minimum. Keep all eligible blocked and failed outcomes in the denominator.
Document every blocked, failed or ineligible task with a reason. Count policy
approvals separately from unplanned intervention. At least 90 percent of
eligible tasks must have result succeeded with intervention false.
Review cost and duration distributions before adopting production budgets.

Coverage status verified requires complete behavioral review of the pinned
contract, its Go implementation and executable acceptance tests. Passing a
scoped test leaves the entry partial until the rest is reviewed. Regenerate
the inventory and run the entire CI matrix after changing an annotation.
All five incident counts must be explicitly zero. Keep production disabled
while any blocker remains.

## Compare a service trial with its queue

When a trial uses one dedicated service queue and one job per task,
export the original queue after the trial and retain the file privately.
The command reads a single SQLite snapshot. It omits workflow requests
and includes job identifiers, repositories, timestamps, state, priority
and workflow IDs. The equivalent MCP call is `service_queue` with
`{"all":true}`. A snapshot over 10,000 jobs or the service response limit
fails instead of returning a prefix.

```sh
umask 077
dk-workflows service queue --all > /srv/private/trial/queue.json &&
  /tmp/dk-qualify --audit /srv/private/trial/audit.json --queue /srv/private/trial/queue.json
```

Use each scheduler job ID as the task ID. Set its admission time to the
RFC 3339 equivalent of `created_ms`, including milliseconds. Include all
seven clients' jobs admitted from the start inclusive to the end exclusive.
Record canceled jobs as failed and interrupted jobs as blocked. Document
any exclusion as ineligible with a reason. Active jobs, missing records,
changed dispositions and successes recorded after the trial block the
comparison. The private report includes `queue_checked` and any mismatches.

The digest checks the exported job list for changes. It cannot authenticate
the operator or detect a deliberately incomplete service history. Review
eligibility, exclusions, categories, approvals, intervention and independent
uptime evidence separately. Audits without a queue export retain the
original operator-attested checks and report `queue_checked: false`.
