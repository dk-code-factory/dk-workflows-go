# GitHub App onboarding

Use a dedicated GitHub.com App installation for one organization per service.
Keep the [operator policy](service-policy.md) in observation mode during
onboarding. Install the App on the target repositories. Record the numeric
App ID, installation ID, client ID, App slug and the numeric user ID of
`<slug>[bot]`. Treat these as operator configuration.

Store the unencrypted RSA PEM key in a private, service-readable file outside
all checkouts. Use mode 0600 or 0400. Keep its parent directory and the
configuration under operator control. Never put a key or token in a
submission, repository, command line, MCP argument or issue. The following
example contains placeholder identifiers.

```json
{
  "app_id": 123,
  "client_id": "replace-with-client-id",
  "slug": "example-developer",
  "bot_id": 456,
  "owner": "scylladb",
  "installation_id": 789,
  "key_file": "/etc/dk-workflows/app.pem"
}
```

Supply the configuration file with `serve --app /etc/dk-workflows/app.json`
alongside `--policy`. For systemd, add the flag to the service's `ExecStart`.
Restart after changing App settings. Use the same private socket for the
following commands.

```sh
dk-workflows service discover
dk-workflows service onboard --repository github.com/scylladb/alternator-client-golang --directory /var/lib/dk-workflows/repos/alternator-client-golang
```

Discovery pages through the [installation repository list](https://docs.github.com/en/rest/apps/installations#list-repositories-accessible-to-the-app-installation)
with metadata-only access and filters it by the operator policy. It can
report future matching clients. Each client still needs a matching checkout
and explicit onboarding. Onboarding verifies the App, active installation,
bot account, requested permissions and single-repository grant. The database
pins an identity digest. A different checkout, installation, bot or repository
ID cannot silently replace the original.

## Permissions and operations

Grant read access for metadata, contents, issues, pull requests, checks,
commit statuses and Actions. The resolver requests write access only in the
following cases.

| Permission | Enabled capabilities |
| --- | --- |
| Contents | Push, merge or release publication |
| Issues | Issue creation or editing |
| Pull requests | PR creation, editing, readiness, replies, resolution, review requests, reviews or approvals |
| Actions | Fork CI approval or reruns |

The service signs [App JWTs](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/obtaining-a-json-web-token-jwt-for-a-github-app)
and renews [installation tokens](https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app)
on demand two minutes before expiry. Credentials stay in process memory and
the environment of the selected Git or gh child. The service disables
personal web sessions. Network Git operations require explicit HTTPS targets.
Checkouts with transport overrides or custom credential helpers are refused.
Cross-repository fork reads outside the installation scope remain blocked.

Verify branch rules, target-specific permissions and provider budgets during
live onboarding. A successful local health check does not establish them.
On a rejected mutation, inspect the original journal before any retry.

## Seven-client observation trial

The [observation example](../examples/alternator-observe.json) names only
the seven catalog repositories. It disables requested jobs and both PR
intake routes on top of the observe preset. Issue implementation, proactive
work, validation, publication, merges and releases are disabled. Installation
tokens request read access only. The service can still record issue and PR
changes without scheduling workflows or spending model budgets.

For a new trial, review the example and provision a private copy outside
all checkouts. Use a fresh service state directory and an empty queue.
Configure the App and run discovery before onboarding each matching checkout.
Verify that all seven are present and no other repositories are enrolled.
Run `dk-workflows service status` to inspect each full-scan timestamp and
cursor. Check `dk-workflows service queue` for unexpected jobs. Keep the
original observations and independent evidence of zero writes for the
[qualification audit](qualification.md). Stop if records are missing or
any job appears. Moving to active work requires a separate operator policy.

## Change polling

With an App configured, the active daemon polls each pinned checkout on
startup when due and every minute by default. Use `serve --poll-interval 2m`
to change the cadence (whole seconds from 1s through 1h). Pause or drain
stops new scans. An in-flight read can finish. Service status includes
per-repository Unix timestamps for the last full scan, update cursor, next
attempt and installation cooldown, plus consecutive failures.

The [repository issues API](https://docs.github.com/en/rest/issues/issues#list-repository-issues)
includes pull requests. Each scan reads open and closed objects in update
order, overlapping the cursor by one second. SQLite keeps the latest state
for each repository and number, including type and update time. This index
is a hint for lifecycle controllers. They must fetch live details and apply
policy before acting. The issue controller below checks intake authority before scheduling.

A full scan every hour repairs pagination drift and removes missing objects.
Scans stop after five minutes, 2,000 pages of 50, or an invalid or repeated
page. Incomplete scans retain the prior snapshot. Failed reads back off
exponentially up to 30 minutes. HTTP 403 and 429 pause polling across the
installation according to [GitHub rate limit headers](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api),
with a one-minute default. Deadlines survive daemon restarts.

## Issue intake

An active App-backed poller now submits a managed development workflow
for each eligible open issue. The developer and autonomous presets use
the exact label `bot:implement` unless overridden. To observe without
starting issue jobs, set `intake.issues` to `disabled`. Use `all` only
when every open issue should be admitted. Initial reconciliation includes
existing issues. Configure the model, attempt limits and repository policy
before enabling intake.

One reserved key per repository and issue number covers duplicate scans
and restarts. The trigger binds numeric identity, URL, title and body.
Live state and labels are rechecked before dispatch and during requirements
reads. Edits do not authorize a replacement job. Inspect the blocked work
before explicitly submitting changed requirements. Issue text supplies
evidence only. It cannot choose tools, permissions, policy or publication
authority.

The assessment retains the diagnosis, reproduction steps or limitations,
testable acceptance criteria and open product questions with its native
evidence. Unanswered questions block design selection. Inspect
`service status --id JOB` for a retained blocker and bounded questions.
Treat all displayed questions as untrusted data. Review the original
workflow and its budgets before resuming any interrupted work.

### Generated issue drafts

The developer and autonomous profiles enable `permissions.generate_draft`.
Turn it off to withhold generated publication authority. Polled issues also
require edit, validation, commit preparation, push and PR creation permissions
to receive a draft plan. Readiness management requires both PR editing and
readiness permission.

The service records the live default branch, a bounded plain subject derived
from the issue number and title, and a fixed body linking the issue. It
reconstructs the plan from the live issue and repository before dispatch.
A changed default branch or edited payload blocks the queued job. The
publication journal then uses that exact authorized content. Direct
requests retain their caller-supplied publication contract.

### Existing pull requests

For open PRs the service compares the numeric author with the pinned App
account. Same-repository App PRs enter the configured `dk-pr-fix` workflow
under `intake.owned_prs`. It handles feedback, base movement, conflict
resolution and CI with their existing workflow gates and permission checks.

To delegate a human PR, add the following field inside an **exact** repository
policy. Supply the PR number as the key, the author's numeric GitHub ID
and the head branch name.

```json
"delegations": {"123": {"author": 456, "branch": "feature/123"}}
```

A mismatched delegation blocks intake. Wildcard delegation and fork writes
are unsupported. All other PRs use `intake.incoming_prs` and the restricted
`dk-pr-review` workflow. Review publication and fork CI approval still need
separate permissions. Incoming reviews cannot edit, commit or push.

The service rechecks actor, author, branches and revision before starting
work. Managed worktrees start at the observed PR commit. Missing commits
are fetched by SHA through the enrolled repository only. For forks the
service checks the base repository's PR head ref. A missing ref stops the
review. Incoming review admission ignores timestamp-only updates to avoid
repeating a review in response to its own publication. Maintenance intake
also considers the issue update time so new feedback can trigger work.

### Review freshness

Incoming reviews also wake on external discussion changes, including
edited reviews, dismissed approvals and thread resolution. The scheduler
filters the App's own new reviews and comments. Publication still checks
the full discussion and original receipts. A verified inline follow-up
requires `respond_to_feedback`.

Each discovered finding gets a separate restricted assignment before the
joint verification pass. Disagreement on status or confirmed location
blocks delivery. Budget for these extra provider attempts. Service approval
and merge checks reject unresolved threads, including outdated ones, and
outstanding change requests. Only current-head approvals from numeric
identities other than the PR author count.
