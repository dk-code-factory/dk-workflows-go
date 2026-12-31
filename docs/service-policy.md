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
* Permission switches are `create_issues`, `edit_issues`, `edit_code`,
  `prepare_commits`, `push_commits`, `create_prs`, `edit_pr`, `mark_ready`,
  `respond_to_feedback`, `resolve_threads`, `dismiss_suggestions`,
  `request_reviews`, `post_review`, `approve_prs`, `approve_fork_ci`,
  `rerun_ci`, `repair_ci`, `resolve_conflicts`, `manage_backlog`,
  `monitor_merges` and `validate`.
* Validation modes are `ci_only` (also accepted as `ci`), `isolated` and `isolated_and_ci` (default).
  Local service validation requires the [isolated executor](isolation.md).
* Merge modes are `disabled`, `explicit`, `owner_approval` and
  `repository_rules`. Methods are `repository_default`, `merge`, `squash`
  and `rebase`. Only the explicit route with a supported method can use the
  current direct merge journal. Automatic routes require their own live checks.
* Release modes are `disabled`, `prepare`, `explicit` and `automatic`.
  Publication requires the corresponding release controller and authorization.

The manager retains the effective policy digest and repository with the job.
On restart it requires a matching service binding. Each selected stage,
SDK callback, guarded source action and new journal dispatch rechecks the
policy. Changes in either direction block stale work until readmission.
Reconcile uncertain effects before starting replacement work. Readback can
still recover an existing publication receipt after revocation.
