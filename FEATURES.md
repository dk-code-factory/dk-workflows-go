# Compatibility inventory

The baseline is [dk-workflows 5.17.1](https://github.com/dk-code-factory/dk-workflows/tree/b03a82cf6972ae2789c52f18257cb0dc6d22c0d6). The Go inventory reads upstream Python as data. The [rollout tracker](https://github.com/dk-code-factory/dk-workflows-go/issues/249) lists the follow-up issues.

| Source | Verified | Partial | Pending | Reference |
|---|---:|---:|---:|---:|
| Runtime and upstream tests | 65 | 0 | 0 | 12 |
| Script entry points | 15 | 0 | 0 | 5 |
| Skill configurations | 29 | 0 | 0 | 0 |

Each verified entry in [coverage.json](upstream/coverage.json) links its reviewed scope to Go code, an issue and executable acceptance tests. The [generated inventory](upstream/inventory.json) includes source identities and reference files for upstream tests and distribution maintenance. CI checks that each named test passes on the primary Linux target. The counts describe the pinned inventory. [Production qualification](docs/qualification.md) also requires independent review, real work across seven clients and 14 days of continuous operation.

For example, the 5.17.1 reply skill omits the heading for inline replies and retains attribution for top-level replies. The managed reply tests check both layouts and preserve the answered comment separately from the routing parent.

## Current implementation status

[Repository guidance and preferences](docs/repository-guidance.md) covers discovery, source adoption and conflict review.

[Issue management](docs/issue-management.md) covers drafting, approval and reconciliation.

[Private reporting](docs/private-reporting.md) covers next actions, progress, spending and recovery.

The [managed development guide](docs/development-workflow.md) covers setup,
local and CI examples, scoped answers and recovery. The available configured
path from request to ready has [offline acceptance
evidence](docs/development-readiness.md#offline-acceptance).

| Area | Implementation | Operating limits |
| --- | --- | --- |
| Host and configuration | CLI and MCP, 32 skills, scoped multi-domain requests, clarification, history and upgrades | Provider availability and connector access require preflight. |
| Development | [Issue intake and implementation](docs/development-workflow.md), review, repair, drafts and [readiness](docs/development-readiness.md) | Completing the selected plan does not establish live readiness. |
| Review | [Independent reviewers](docs/independent-reviewers.md), simplification, native evidence and scoped HTTPS reviewers | Configure ordinary reviewer coverage. Verify external services during onboarding. |
| Tasks and alternatives | [Checklists, reassessment and comparison history](docs/task-checklists.md), retained budgets and original receipts | Changed evidence requires refresh. Historical results cannot establish current coverage. |
| Repository guidance | [Preferences](docs/repository-guidance.md), [decisions](docs/repository-decisions.md), [integration preflight](docs/integration-preflight.md) and [policies](docs/decision-policies.md) | Large selections may need subdivision. Knowledge alone grants no permission. |
| Validation | [Seven client profiles](docs/client-validation.md), [isolated recipes](docs/isolation.md), [CI learning](docs/ci-flakes.md) and [fork gates](docs/fork-ci-approval.md) | Provision images and dependencies before use. Live client CI still requires qualification. |
| PRs and feedback | [Review requests, drafts and partitions](docs/pr-management.md), [replies and resolution](docs/feedback-finalizers.md), [journaled publication and merge](docs/pr-publication.md) | Approval and merge have separate gates. Reconcile uncertain effects before retrying. |
| Workspaces and commits | [Managed edits](docs/implementation-effects.md), [series inspection and cleanup](docs/commit-preparation.md) and private index replay | Unsupported resources and merge-topology rewrites block the affected operation. |
| Service | [GitHub App](docs/github-app.md), [queue](docs/scheduler.md), [client coordination](docs/client-capabilities.md), [operations](docs/service-operations.md) and [releases](docs/releases.md) | Enroll repositories under operator policy. Real releases require separate authorization. |

Offline compatibility tests check all bundled skills at preflight and exercise the default fix and review graphs with a configured ordinary reviewer and simulated external effects. Managed PR alternatives use the live PR store for both routes. A direct `dk-pr-review-alternatives` request needs an `alternatives_request` JSON file with `origin` set to `user`, the canonical skill, source, and the original request ID and instruction in `id` and `instruction`. Development uses its own pre-PR issue assessment. A custom bounded semantic analysis plan is available in `examples/analysis-plan.json`.

Go-only reviewer schedules support `each_cycle`, `start`, `end` and `both` in
bounded plans and standalone reviewer calls. Managed run-phase completion survives
restart and source edits as historical evidence. Associated development fix plans
now verify findings, apply managed focused repairs, validate in the resolved mode
and refresh affected current-source review under the original allowances.
Historical-only coverage, unverified findings and unresolved concerns block
completion. See [fix cycles](docs/fix-cycles.md) for recovery and verification limits.

| Feature family | Required behavior |
| --- | --- |
| Ownership and routing | Numeric host account identities; route own PRs to fixing and others to incoming review. |
| Configuration | Skill defaults/schemas, user/upstream/repository/invocation precedence, legacy process records, domain policies, configuration admission/history. |
| Preferences and repository rules | Existing XDG catalogs, scoped path/mode matching, conditional handoffs, source discovery and explicit overrides. |
| Tasks and recovery | Contract-v2 identities, input capture, immutable originals, claims, partial reuse, targeted invalidation, compact resume, completion checks, retained cycle/retry budgets. |
| Native execution | Provider/model/effort selection, ordered/parallel plans, independent reviews, genuine native results and cancellation. |
| Alternatives | Purpose assessment, scoring, comparison, selection, impact/alignment/verification, once-per-PR history and explicit reassessment. |
| Review | Selected external reviewers, simplification, independent finding verification, anchored outputs and post authorization. |
| Fixing and feedback | Complete conversation reads, unresolved threads, finding anchors/follow-ups, fixes, replies and resolution. |
| Drafting and prose | PR/issue fields, decisions/reconciliation, plain English and ASD-STE100 edits. |
| Commits and splitting | Full series, grouping/messages, tree/author/trailer preservation, scope sizing, draft PR partitions and exact leases. |
| Publication | Prepared intent, fresh head/base/policy checks, one dispatch, uncertain reconciliation, verified receipts, no-resend dispositions and separate approval/merge authorization. |
| CI | Exact-head checks, retained deadlines/extensions/reruns, fork approval, issue-backed flakes, named-test evidence and infrastructure diagnosis. |
| Storage compatibility | XDG paths, Python canonical hashes, JSON formats, locks, claims, original results, budgets and journal receipts; never reset damaged/unknown state. |
| Maintenance | Offline tests, build/release CI, bundled native assets and source provenance. |

Dedicated live fixtures verified a GitHub Actions wait and classification of
a named Go test failure under a current and then withdrawn declaration. The
Go integration broker also verified scoped documentation changes and connector
credential revocation against HTTPS fixture services. The Claude source-only
workflow verified the original reviews, selective document refresh on the same
workflow ID and scoped connector revocation. Claude and Codex each passed the
restricted assignment and targeted Go test. Both managed runs recovered their
original drafts after interruption, passed CI on the repaired heads and marked
the original PRs ready.
[Live verification inventory](https://github.com/dk-code-factory/dk-workflows-go/blob/main/scripts/live-fixture/README.md#verification-inventory)

## Bundled skills

- `dk-workflows:dk-alternatives-review`
- `dk-workflows:dk-asd-ste100`
- `dk-workflows:dk-ci`
- `dk-workflows:dk-ci-approve`
- `dk-workflows:dk-ci-flakes`
- `dk-workflows:dk-code-simplify`
- `dk-workflows:dk-commit-message`
- `dk-workflows:dk-commit-split`
- `dk-workflows:dk-config`
- `dk-workflows:dk-develop`
- `dk-workflows:dk-issue`
- `dk-workflows:dk-issue-alternatives`
- `dk-workflows:dk-plain-english`
- `dk-workflows:dk-pr-alternatives`
- `dk-workflows:dk-pr-approvers`
- `dk-workflows:dk-pr-decisions`
- `dk-workflows:dk-pr-description`
- `dk-workflows:dk-pr-feedback-address`
- `dk-workflows:dk-pr-feedback-read`
- `dk-workflows:dk-pr-feedback-reply`
- `dk-workflows:dk-pr-fix`
- `dk-workflows:dk-pr-iter`
- `dk-workflows:dk-pr-publish`
- `dk-workflows:dk-pr-review`
- `dk-workflows:dk-pr-review-alternatives`
- `dk-workflows:dk-pr-review-post`
- `dk-workflows:dk-pr-reviewers-run`
- `dk-workflows:dk-pr-split`
- `dk-workflows:dk-preferences`
- `dk-workflows:dk-repo-onboard`
- `dk-workflows:dk-repo-decisions`
- `dk-workflows:dk-validation`

Associated managed fixing also coordinates complete per-item feedback, focused
repairs and separately verified answers. Selected description, prose, decision,
full-series commit and validation finalizers retain their own applicable proof.
The scoped fixing publication stage consumes verified answers/metadata through
the existing journal, with separate thread-resolution permission and no-resend
reconciliation. See [feedback and finalizers](docs/feedback-finalizers.md).
[Standalone publication](docs/pr-publication.md) accepts explicit actions.
[Managed development readiness](docs/development-readiness.md) has a separate opt-in gate.
