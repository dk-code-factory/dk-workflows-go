# Publish an authorized PR action

Start `dk-workflows:dk-pr-publish` through the Go MCP plugin with the original
request, absolute checkout directory, canonical PR URL and one concrete action
in `inputs.publication`. Supply the full reviewed head, the base SHA from the
PR, and the current target branch tip. The last two SHAs can differ. The
runtime compares all three with GitHub and uses the original request to
scope permission.

```json
{
  "skill": "dk-workflows:dk-pr-publish",
  "request": "Set the title of PR 7 to Correct the date filter",
  "directory": "/work/example",
  "pr": "https://github.com/owner/example/pull/7",
  "inputs": {
    "publication": {
      "kind": "edit-pr",
      "pr": "https://github.com/owner/example/pull/7",
      "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      "base": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
      "target": "cccccccccccccccccccccccccccccccccccccccc",
      "fields": {"title": "Correct the date filter"}
    }
  }
}
```

| Kind | Additional fields |
| --- | --- |
| `edit-pr` | `fields.title`, `fields.body`, or both. Only supplied fields are edited. |
| `reply-comment` | Exact comment `body`. |
| `reply-inline` | Exact reply `body` and numeric root comment `parent`. |
| `resolve-thread` | GraphQL `thread`, numeric root comment `parent`, and `answer_operation` from a verified inline reply on the same thread and head. |
| `request-review` | `reviewers` and/or `team_reviewers` with explicit GitHub logins and organization team slugs. Go verifies current recipient identities and repository access. |
| `post-review` | `event` (`COMMENT`, `REQUEST_CHANGES`, or `APPROVE`), `body` and/or `comments` with `path`, `line`, `side`, and `body`. Inline locations must identify changed lines at the reviewed head. `dk-pr-review-post` accepts this same explicit payload. |
| `merge-pr` | Separate explicit `authorize_merge: true` and optional `method` (`squash`, `merge` or `rebase`). Omission uses the configured `default_merge_method`. |

The current owning fix or incoming-review policy governs each action. Approval
also needs separate approval permission, and the author cannot approve their
own PR. Merge has its own explicit authorization, which can apply to the
author's PR without posting an approval.

A fresh explicit merge first checks for uncertain publications and reconciles
pending fork approvals without resending. When a fork needs permission to
run CI, the controller performs the configured incoming review with posting
disabled. It requires the configured execution approval finalizer and current
permission. A changed target, uncertain finding or unavailable review blocks
the action. It then observes CI at the authorized head. A retry uses the same
publication authority and retained observation deadline. A pending or
verified merge goes directly to reconciliation.

For merge, use a clean checkout at the published head with configured native
reviewers and a prepared runtime. Go requires completed clean review evidence
and a separate independent verification at the reviewed source. It also
checks GitHub's current review decision and merge state, repository write
access and support for the selected merge method, and the exact current Actions
attempt and required checks. An optional skipped check can coexist with
successful current checks. Each required check needs a passing observation
from the correct app. A missing or unavailable required check blocks merge.

## Merge after iteration

For an explicit combined instruction, start a managed `dk-pr-iter`,
`dk-pr-fix` or `dk-pr-review` workflow. Use the exact original request
and canonical PR in the separate grant. For example,

```json
{
  "skill": "dk-workflows:dk-pr-iter",
  "request": "Iterate on PR 7 and merge it when ready.",
  "directory": "/work/example",
  "pr": "https://github.com/owner/example/pull/7",
  "inputs": {
    "merge_after": {
      "pr": "https://github.com/owner/example/pull/7",
      "instruction": "Iterate on PR 7 and merge it when ready.",
      "authorize_merge": true,
      "method": "squash"
    }
  }
}
```

Omit `method` for the publisher default. The original managed run owns
the grant. Routing preserves the instruction alongside configured guidance.
The selected fix or review must complete with no outstanding findings or
missing coverage. The publisher then checks the resulting PR revision using
the standalone review, verification, CI and repository gates above.
The grant cannot authorize an approval. Analysis-only and service jobs
cannot use it. An existing workflow without this admission cannot acquire it
on resume. Cancel the run if the instruction is withdrawn.

Resume the same ID after interruption. A prepared merge must still match
the resulting revision. After dispatch the controller reconciles the
journaled operation directly, even if the PR has closed.

## Reconcile a publication

Save the returned workflow ID and operation path. Inspect the retained run
with `workflow_status` and resume that ID with `resume_workflow`. Use an explicit
retry when the retained task is blocked and requests one. For an already
dispatched action, this reobserves the effect from GitHub and preserves the
original intent. It issues no second publication. A different operation for
the same PR waits while a previously dispatched effect remains uncertain.

The private reviewer request journal records bounded host identifiers
from `CODEX_THREAD_ID`, `CLAUDE_SESSION_ID` and `DK_WORKFLOW_RUN_ID` when
available. It stores the response digest and size, and records exit and
HTTP status when available. A later reconciliation failure is separate
from the original send failure. Neither failure proves delivery.

For a new review-request operation, Go retains the already pending recipients
and a bounded snapshot of earlier request events. It sends only the new
recipients. Recovery verifies a new timeline event from the original actor for
each exact user or team, even if someone has submitted a review or team
auto-assignment has replaced the team with individual reviewers. Entries
prepared before timeline capture continue to use their current-list receipt.

The low-level `publication list` and `publication show` commands inspect the
existing journal. Standalone workflow operations retain their original
permission and scoped policy checks on reconciliation. Reconcile these
operations by resuming their owning workflow.

GitHub accepts an exact head SHA on merge and the reviewed commit on a review.
Other action endpoints use reads immediately before and after the write.
GitHub cannot atomically bind all permissions, the PR and its branch refs to
these mutations. An observed effect remains in the journal if a later guard
fails. An ambiguous effect stays uncertain and blocks dependent writes.
