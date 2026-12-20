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
candidate bytes before the managed repair is committed and pushed, including
any local validation recipe selected by the fix plan. The fresh GitHub snapshot
must still contain each check accepted by selected CI tasks on the same head
and must observe at least their accepted workflow attempts.

The readiness journal records immutable iteration and execution receipt
references and a current GitHub observation. An answer authorizes its exact
boundary, changes and evidence. A previous source-edit answer does not authorize
marking ready. Resume revalidates the retained accepted evidence and can reuse
unchanged selected work under its original budget.

A confirmed external head, base or relevant input change invalidates readiness.
A successful read that confirms changed [integration evidence](integration-preflight.md)
can invalidate readiness on the same Git head. The next workflow execution
returns its own earlier ready transition to draft before admitting a new
iteration. The fresh iteration re-observes its selected CI checks under the
original check requirements. In local mode, the verified re-draft event also
authorizes fresh execution of the originally selected validation recipes whose
prior receipts cannot be reused. The controller retains the prior receipts and
checks the corrective draft and the new validation receipt before releasing
readiness. An unavailable, uncertain or denied read suspends
current readiness and leaves the GitHub draft state alone. Status preserves `ready_at_completion`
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

## Offline acceptance

`TestDevelopmentAcceptanceSmallBugLocalAndCI` runs the same Go regression
in both validation modes. The real workflow manager admits the issue, runs
alternatives before implementation, publishes the first code as a draft and
continues into the selected `dk-pr-iter` route. A failed check leads to a repair,
current-head review and completion of the selected finalizer. In CI mode, the
repair worker can run the named regression locally without a decision question.
The validation broker rejects its request to run the entire suite locally.
The repaired remote head must pass the current Actions attempt.

Both paths lose the response to the ready mutation. A fresh manager resumes the
same workflow and reconciles the original journal intent against the observed
remote state. The test checks the published regression and repair, the ready
receipt for that head, and preservation of the original task calls and budgets.
Fixtures use isolated Git worktrees, a local bare remote, private store
directories and simulated provider and GitHub responses.
The MCP transport test `TestDevelopmentDraftExposedPluginStartsAndResumesSameIteration`
exercises the same request and resume entry points through the server.

Focused tests exercise the remaining fault conditions at their owning boundaries.

| Scenario | Evidence |
| --- | --- |
| A competing push during editing, CI waiting, publication or readiness | `TestExternalIntegrationActualFourBoundaries` discards the prior head's proof and integrates the compatible commit. `TestDevelopmentReadinessHeadMovesDuringMarkReady` and `TestDevelopmentReadinessRecoversAndRedraftsOnExternalPush` check the remote draft transition and the later ready receipt for the new head. |
| Closure, merge, ref deletion, permission or API loss | `TestExternalIntegrationLifecycleStopsBeforeMutation` checks stopped edits. `TestInitialPublicationTerminalObservationWindowsRetainStop` and `TestDevelopmentDraftIterationRechecksLifecycleAndPermission` check retained workflow stops around publication and iteration. |
| Missing, cancelled, skipped, unavailable or pending checks | `TestReadinessEvidenceRequiresSuccessfulSelectedChecks` rejects incomplete snapshots. `TestDevelopmentReadinessRecoversAndRedraftsOnExternalPush` rejects current readiness during unavailable CI reads and re-drafts when it observes a pending newer attempt despite retained successful older jobs. |
| Same-head integration evidence change | `TestDevelopmentReadinessRedraftsOnConfirmedIntegrationDrift` suspends readiness during unavailable or denied reads, re-drafts on confirmed drift, and recovers a lost response before refreshing only the affected review. |
| Foreign files and interrupted edits, commits, pushes and draft creation | `TestExternalIntegrationManagerRestartRoutesForeignDirtThroughController`, `TestManagedImplementationInterruptedEffectsReconcileWithoutReplay`, `TestCommitPreparationInterruptionWindows` and `TestInitialPublicationProcessDeathRecovery` verify ownership and original effect recovery. `TestDevelopmentReadinessChecksPublishedLocalRepair` excludes a rejected local candidate from published history. |
| Path and semantic decision scopes | `TestActionGatePausesDependentsReusesSiblingsAndWholeStop` and `TestActionGateIndependentSemanticAssessmentCannotGrantPermission` exercise selective pause and explicit authorization. `TestDevelopmentReadinessRequiresNewScopedAnswerAfterHeadChange` checks that each changed ready revision requires its own answer. |
| Stale flake and documentation evidence and missing capabilities | `TestEveryFailureRequiresFreshExactIssueProof` rejects old flake evidence. `TestTypedKnowledgeActualSDKManagedRestartSelectiveInvalidation` replaces a valid versioned document and checks that the consumer and its dependent become incomplete while an unaffected sibling reuses its original SDK result. `TestTypedKnowledgeCapturedExternalDocumentationReachesSDK` also covers expired and damaged captures. `TestSetupUnavailableCapabilityBlocksOnlyAffectedSDKSkills` checks scoped blocking, and `TestDevelopmentReadinessRedraftsStaleHeadWhileSetupBlocksWork` verifies that a missing connector remains visible during readiness recovery. |

Run the two-mode fixture with:

```sh
go test -race ./internal/workflow -run '^TestDevelopmentAcceptanceSmallBugLocalAndCI$' -count=1
```

CI inventories the complete test parent in its own command. This evidence
covers the deterministic controller and recovery behavior with simulated
services. Live authentication, provider restrictions and service responses
require separate exercises.
