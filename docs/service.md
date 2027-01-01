# Local workflow service

Use a dedicated Linux account with its own XDG state, Git checkouts and
prepared native SDK runtime. Start with an [observe policy](service-policy.md).
Keep the policy in an operator-controlled directory outside all repositories.
The daemon accepts local clients running as its own user. Possession of that
account permits submissions and queue administration.

```sh
export DK_WORKFLOWS_SOCKET="$XDG_RUNTIME_DIR/dk-workflows/service.sock"
dk-workflows serve --policy /etc/dk-workflows/policy.json --provider codex --max-workflows 4
```

The foreground process accepts `--runtime`, `--model`, `--provider claude` and
`--socket`. Set an explicit model or configure each workflow. The socket
directory must be owned by the service user and have mode 0700. The server
creates a mode 0600 socket. One dispatcher owns the [queue](scheduler.md).

From another terminal with the same socket setting, run

```sh
dk-workflows service health --wait 20s
dk-workflows service onboard --repository github.com/o/r --directory /var/lib/dk-workflows/repos/r
dk-workflows service submit --input /path/to/submission.json
dk-workflows service queue --after 0
dk-workflows service status --id "$JOB_ID"
```

A submission wraps the existing plugin workflow input. Use a stable key to
recover from a lost response. Record the returned job ID. The job's
`workflow` field identifies the original plugin record once admitted.

```json
{
  "repository": "github.com/o/r",
  "key": "review-example-1",
  "priority": 2,
  "depends": [],
  "workflow": {
    "directory": "/var/lib/dk-workflows/repos/r",
    "skill": "dk-workflows:dk-code-simplify",
    "request": "Inspect the parser and report simplifications without editing."
  }
}
```

Onboarding checks the Git root, origin, policy and private storage boundaries.
The service repeats these checks at dispatch. The repository must be listed
in the operator policy. Local registration alone does not authorize GitHub
operations. Remote development and PR assignments require [GitHub App onboarding](github-app.md). Use managed workspaces for development.

Run `dk-workflows service mcp` as a stdio client for the same socket.
It advertises `service_discover`, `service_submit`, `service_onboard`, `service_queue`,
`service_status`, `service_health`, `service_pause`, `service_resume` and
`service_drain`. The submission object above is also the MCP tool argument.
Disconnecting a client leaves accepted work in the queue.

## Shutdown and restart

* `service pause` stops new claims. Submissions remain available.
* `service drain` also refuses new jobs. Poll `service status` until
  `status.drained` is true. Queued jobs remain intact.
* `service resume` enables new claims and submissions. Queue mode survives
  restart. This command does not retry a failed workflow.
* SIGTERM and SIGINT close the socket and cancel active work cooperatively.
  Drain before planned maintenance. Interrupted work requires reconciliation
  before replay. Do not remove the database or publication evidence.

The [systemd unit](../deploy/dk-workflows.service) expects the binary at
`/usr/local/bin/dk-workflows`, a `dk-workflows` user and group, and the policy
at `/etc/dk-workflows/policy.json`. Keep checkouts and runtime files under
`/var/lib/dk-workflows`. The unit uses `/run/dk-workflows/service.sock`.
Set that path for clients. Startup checks the policy and SQLite connection.
The health response concerns the local service only. Verify App permissions,
model availability and isolated validation separately before production.

## Reports and metrics

Use `dk-workflows service report` or MCP `service_report` to get cumulative
job counts and usage snapshots, both by repository and across all jobs.
The private service socket also accepts a Prometheus text scrape.

```sh
curl --unix-socket /run/dk-workflows/service.sock http://localhost/metrics
```

Use a trusted local collector. Access to this socket also grants operator
commands. Never proxy it directly to the network. Metrics have the
`dk_workflows_` prefix and a repository label. No task text, labels, model
responses, submission keys or checkout paths enter metric labels. The daemon
writes JSON claim and stop events to stderr. Correlate job and workflow IDs
with status, the original run and publication journal for detailed evidence.

* `jobs_queued`, `jobs_running`, `recovery_backlog` and `needs_intervention`
  give queue and operator workload. The latter counts blocked or interrupted
  jobs. `long_wait_or_run` flags queued or running jobs after one hour since
  the last scheduler transition. Check workflow progress before intervening.
* `completion_fraction` counts terminal jobs over admissions. `success_fraction`
  counts successes over completed jobs. Duration covers the first claim
  through terminal transition including recovery downtime. Use
  `duration_seconds_sum` and `duration_count` for the mean. Older jobs
  without start timestamps do not contribute to duration.
* `stop_*` identifies stop stages. `pending_publications` counts unresolved
  effects observed on a job's targets. Multiple jobs can see the same
  outstanding obligation. `publication_failures` counts journal operations
  marked not applied with explicit workflow attribution.
* Verified SDK receipts supply provider input, output and cache read/write
  tokens. `reported_usd`, `estimated_usd` and `charged_usd` have separate
  receipt counts. Missing amounts remain absent. `attempts`, `retries`,
  `ci_repairs`, `ci_reruns`, `review_cycles` and `findings` describe repeated
  work and primary report findings. Linked development subjects share
  allowance counters.

Observations are replaced periodically during execution and on exit.
Treat these as gauges. Missing samples, unavailable usage and unverified
attempts are counted separately. A report is an operational snapshot and
cannot authorize spending or prove an external effect.

### Issue and merge handoff

New polled issue jobs reserve their generated `dk-workflows/JOB` branch.
A PR maintenance job on that branch waits until the original run releases
ownership. The scheduler retains the association between a job and its
verified PR link, including the original source and policy digests.

With `monitor_merges` enabled, polling checks closed tracked PRs for a
merged revision on the target branch. `service status --id JOB` exposes
the handoff and the observed merge when available. An observed merge does
not establish that a particular App write succeeded. The original job
state and publication journal remain separate. The scheduler upgrade to
schema 8 adds these associations and merge observations. Existing jobs
without retained links keep their original state.

### Coordinating repositories

Use `service coordinate --input group.json` or MCP `service_coordinate`.
Supply two to 64 distinct onboarded repositories. Each child takes its
own workflow input and optional priority. Put prerequisites first.

```json
{
  "key": "affinity-review-1",
  "children": [
    {
      "repository": "github.com/scylladb/alternator-client-golang",
      "workflow": {
        "skill": "dk-workflows:dk-develop",
        "request": "Implement the approved key affinity change and regression tests.",
        "managed_workspace": true,
        "directory": "/srv/clients/golang"
      }
    },
    {
      "repository": "github.com/scylladb/alternator-client-python",
      "after": ["github.com/scylladb/alternator-client-golang"],
      "workflow": {
        "skill": "dk-workflows:dk-develop",
        "request": "Implement the approved key affinity change for Python.",
        "managed_workspace": true,
        "directory": "/srv/clients/python"
      }
    }
  ]
}
```

Each repository must admit the request independently. No child inherits
another's answers, publication permission, validation or budget. The example
does not grant draft creation. Supply the ordinary development publication
contract for a draft. Set `require_merge` on a prerequisite to wait for
both its successful workflow and its observed merge. That option requires
an App, monitoring permission and a PR or initial publication plan.

The scheduler stores all children and dependencies in one transaction.
Reusing the same key and resolved inputs returns the same parent. Inspect
`service status --id PARENT` for child jobs, outstanding merges and
blocked dependencies. Only a fully successful group reports `complete`.
Schema 9 adds the parent and child tables.

See [offline backup, restore, upgrades and retention](service-operations.md) and [release control](releases.md).
