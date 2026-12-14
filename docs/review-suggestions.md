# PR review suggestions

Explicit suggestion actions support native GitHub suggestion blocks and reviewed
prose fixes, including [the GitHub Code Quality example in issue #76](https://github.com/dk-code-factory/dk-workflows-go/issues/76).
The caller assesses the recommendation against current code and repository
requirements before preparing an action. Bot text cannot grant publication
permission or substitute for that assessment.

## Inspect and prepare

Save the comment ID in a JSON file, for example `selection.json`:

```json
{"comment_id": 4902140698}
```

```sh
dk-workflows suggestion inspect \
  --pr https://github.com/scylladb/python-driver/pull/1355 \
  --input selection.json
```

Inspection returns the original comment, `source_hash`, current `head`, target
tip and head branch/repository. Copy the returned head and source hash into the
reviewed request. For a prose recommendation, supply complete file contents:

```json
{
  "comment_id": 4902140698,
  "source_hash": "HASH_FROM_INSPECTION",
  "head": "FULL_HEAD_FROM_INSPECTION",
  "reason": "Checked the proposed change against the current retry API and callers.",
  "message": "Fix retry policy return value",
  "validation": "ci",
  "changes": [
    {
      "path": "tests/integration/_schema.py",
      "before": "COMPLETE_CURRENT_FILE_CONTENTS",
      "after": "COMPLETE_REVIEWED_REPLACEMENT"
    }
  ]
}
```

Omit `changes` to prepare one ordinary native suggestion automatically. This
requires a single closed suggestion block, a current right-side line range and
a comment anchored to the current head. Multiple blocks, offset syntax, outdated
anchors and prose require explicit reviewed changes. A changed source hash or
file context requires reassessment. Before-content Git blob IDs can also be
supplied as `before_blob` instead of `before`.

```sh
dk-workflows suggestion prepare \
  --pr https://github.com/scylladb/python-driver/pull/1355 \
  --input reviewed-suggestion.json
```

Preparation reads GitHub and saves a private publication operation; it does not
commit. Inspect its `request.approved` field, including generated native changes,
before committing. The approved payload contains replacement bytes and original
blob identities, so it does not duplicate original file contents already pinned
in Git.

## Commit and validate

```sh
dk-workflows suggestion commit --operation /absolute/private/operation.json
```

This explicitly publishes one new commit on the PR's head branch, including for
fork PRs. It checks the current owning workflow's `push_commits` permission,
actor, original comment, head branch, target tip and original file contents. The
CLI uses the fixing policy by default; an explicit `--skill` selects the owning
fix/review policy. Incoming-review defaults deny suggestion commits. The
GraphQL [createCommitOnBranch operation](https://docs.github.com/en/graphql/reference/commits#createcommitonbranch)
atomically compares the expected branch head. GitHub uses the authenticated
account as the new author; supplied message attribution/trailers are preserved
and a `Suggestion:` source link is appended. Existing commits are not rewritten.
The local checkout, index and foreign changes are untouched.

The CLI and structured feedback controller then wait for CI on that exact new
commit through the existing CI observer and retained deadlines. A successful
commit receipt alone does not establish successful validation. Failed, missing,
cancelled or changed-head observation returns an incomplete result and preserves
the commit receipt. Local validation mode and configured additional validation
commands currently block publication because their controlled executor is not
available. This entry does not run arbitrary shell commands.

Use `suggestion reconcile --operation /absolute/private/operation.json` after an
interrupted or uncertain commit. It reads GitHub, verifies the commit's parent,
actor, message, complete changed-file set, blob contents and modes, and resumes
CI observation. It never sends the mutation again. Recovery searches at most 100
first-parent commits; missing or conflicting evidence remains unresolved. The
branch update is conditional, while PR closure, retargeting, comment edits and
permission changes have pre/post checks and can still race with that update.

The current edit scope is one to 32 existing regular non-executable UTF-8 files,
with at most 8 MiB of submitted before/after contents. Additions, deletions,
symlinks, submodules, executable-mode changes and binary files are rejected.
Replies, thread resolution and review dismissal remain separate operations.

## Dismissal

Submit `comment_id`, `source_hash` and a concrete `reason` with
`suggestion dismiss --pr PR_URL --input dismissal.json`.

GitHub's [Code Quality UI](https://docs.github.com/en/code-security/how-tos/maintain-quality-code/fix-findings-on-a-pr)
offers **Dismiss finding**, but the documented [public Code Quality API](https://docs.github.com/en/rest/code-quality/code-quality)
does not expose a dismissal operation. The result therefore reports
`status: "unsupported"`, `dismissed: false`, the supplied reason and the source
identity. No comment, finding, thread or review is changed. A resolved thread or
a dismissed review is never used as a substitute. Inspection/dismissal outcomes
need no additional persistent store because no paid assessment or uncertain
external mutation is performed.

## Plugin requests

Call the existing `dk-workflows:dk-pr-feedback-address` entry with explicit
`inputs.action`: `suggestion-inspect`, `suggestion-dismiss`,
`suggestion-prepare`, `suggestion-commit` or `suggestion-reconcile`. Other inputs
match the CLI request above; commit/reconcile use `inputs.operation`. The
existing thin skill forwards these inputs to Go. Owning fix/review invocation
permission overrides remain binding. An unsupported dismissal returns an
incomplete outcome. Ordinary unstructured feedback keeps its existing semantic
leaf behavior; this feature does not complete the entire fix workflow.

Offline fixtures cover native/prose acceptance, unsupported dismissal, changed
source/head/files, permission withdrawal, fork routing, conditional branch
updates, lost responses, exact commit receipts, current-head CI and recovery.
They perform no authenticated GitHub mutations or model calls; live mutation
behavior has not been exercised by these tests.
