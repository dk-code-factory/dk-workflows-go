# Managed development readiness

Set `development.manage_readiness: true` in the original managed development
request alongside `managed_workspace: true` and `development.link_pr: true`. This
authorizes marking a workflow-associated draft ready and returning the workflow's
own ready state to draft when its evidence becomes stale. Initial branch and PR
creation keep their separate [initial publication](initial-publication.md)
permission. Merging also requires separate permission. Resume keeps the original
permissions.

Go requires a complete selected iteration for the exact published head, base and
target. A successful current-head reviewer, every selected task and finalizer,
selected local validation or exact current CI attempts, and any applicable
scoped decision must have acceptable evidence. Pending, missing, cancelled
or skipped checks cannot release the gate. Local validation must succeed on the
candidate bytes before the managed repair is committed and pushed. When remote
checks are present, their current evidence also applies.

The readiness journal records immutable iteration and execution receipt
references and a current GitHub observation. An answer authorizes its exact
boundary, changes and evidence. A previous source-edit answer does not authorize
marking ready. Resume revalidates the retained accepted evidence and can reuse
unchanged selected work under its original budget.

A confirmed external head, base or relevant input change invalidates readiness.
The next workflow execution returns its own earlier ready transition to draft
before admitting a new iteration. Temporarily unavailable observations block
the current result until a later read. Status preserves `ready_at_completion`
and its receipt and reports the observed GitHub draft state when available.
Passive status leaves current `ready` unknown when only refs and timeline match.
Resume checks the full proof. If repository setup blocks new work, resume
can still reconcile a pending transition and re-draft a provably stale head
under the original authority, then reports the setup blocker.
Closed and merged PRs stop the workflow.

GitHub's ready and draft mutations accept a PR ID rather than an expected Git
revision. The controller checks the target and evidence before dispatch, then
reads the current PR and transition event. It can detect a competing change
visible during those reads and invalidate readiness. A change after the final
read is visible on a subsequent observation. A lost response is reconciled from
the original journal and the next attributed GitHub timeline event, without
resending. An unavailable or ambiguous event leaves the transition unresolved.
