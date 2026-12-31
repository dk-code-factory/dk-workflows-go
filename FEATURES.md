# Compatibility inventory

The baseline is [dk-workflows 5.17.1](https://github.com/dk-code-factory/dk-workflows/tree/b03a82cf6972ae2789c52f18257cb0dc6d22c0d6). The Go inventory reads upstream Python as data. The [rollout tracker](https://github.com/dk-code-factory/dk-workflows-go/issues/249) lists the follow-up issues.

| Source | Partial | Pending | Reference |
|---|---:|---:|---:|
| Runtime and upstream tests | 65 | 0 | 12 |
| Script entry points | 15 | 0 | 5 |
| Skill configurations | 29 | 0 | 0 |

Each partial entry in [coverage.json](upstream/coverage.json) names a Go implementation and representative executable tests for the stated scope. Only candidate inventories may contain pending entries. Each partial entry has an `issue` number in this repository. Reference entries cover upstream tests and distribution maintenance. The Go suite checks source identities and links. CI requires each linked test to pass on the primary Linux target. Full behavioral parity remains open.

For example, the 5.17.1 reply skill omits the heading for inline replies and retains attribution for top-level replies. The managed reply tests check both layouts and preserve the answered comment separately from the routing parent.

## Current implementation status

[Repository guidance and preferences](docs/repository-guidance.md) covers discovery, source adoption and conflict review.

[Issue management](docs/issue-management.md) covers drafting, approval and reconciliation.

[Private reporting](docs/private-reporting.md) covers next actions, progress, spending and recovery.

The [managed development guide](docs/development-workflow.md) covers setup,
local and CI examples, scoped answers and recovery. The available configured
path from request to ready has [offline acceptance
evidence](docs/development-readiness.md#offline-acceptance).

| Area | Available in Go | Remaining |
| --- | --- | --- |
| Host plugin | Codex/Claude manifests, 32 thin skills, Go MCP queue/status/wait/cancel/resume and scoped clarification answers, dependency-scoped blocking, locked continuation, decision read tools, retained interrupted outcomes and existing configuration namespace | Unsupported workflow controllers below remain blocked; multi-domain configuration admission remains open |
| Configuration | Natural-language inspection, prior decision review, scoped skill edits and resets with explicit approval, schemas/defaults, scoped precedence, aliases/process routes, scoped CI exception settings and PR partition preferences, upgrade assessment and recovery with separate fork and base CI ownership, saved agent settings and consumed role overrides/appends; automatic repository/upstream identity; exact sourced CAS admission, compact revision history/applied receipts and interruption reconciliation; compatible instruction-source selection, read-only partial setup inventories and actual native guidance/freshness admission | Additional domain adapters, generalized environment/version/authentication probes and additional connector operations |
| Development intake | CLI `develop` and thin `dk-develop`, issue/plain-request admission, original scoped authority, required native issue-alternatives assessment/comparison/selection, private sourced human choices, managed implementation and commit preparation, automatic authorized first-code branch/open-draft publication, durable same-ID association then actual configured `dk-pr-iter` tasks/finalizers, original native/effect/budget recovery and eventual-PR linkage including originless binding, opt-in current-head readiness and re-draft on confirmed source or integration evidence changes | Readiness is observed during workflow execution and explicit resume |
| Execution | Deterministic groups/finalizers, preflight, optional-stage handling, global leaf limit, Codex/Claude native assignments and [configured external PR reviewers](docs/independent-reviewers.md), cancellation receipts, explicit retained lifecycle transitions and immutable sibling reuse, selective consumed-evidence freshness | Live external reviewer verification |
| Tasks | Compatible capture/hash/subject formats, immutable originals, validated native evidence, claims, budgets, managed read-only leaf reuse, scoped logical/physical source bindings, input/dependency invalidation, retained stale outputs, required generated checklist validation and bounded managed completion-only recovery, explicit targeted semantic reassessment with retained allowances, [saved assignments, atomic batches, progress, hook recovery and historical checklists](docs/task-checklists.md) | Specialized alternatives and nested reviewer workflows, verification of additional historical formats |
| Human-decision policies | Structured/sourced semantic admission, immutable additive authority, scoped retained clarification/explicit-answer reuse, preference/decision proof freshness, whole-stop distinction; exact effect-bound permissions and independent native semantic assessments through existing control/receipts; shared edit/source-callback/suggestion/fork-publication enforcement and stage/commit/push/readiness consumption contract; stable private decision reports on status/wait/list/answer/resume, CLI answers, immutable user-answer originals and locked current-scope admission across restart | Automatic policy extraction |
| Preferences | Existing catalogs, ownership, glob/path/mode matching, conditional handoffs, CAS proposals/commits | Full semantic contradiction admission and rendered guidance |
| Repository decisions | Private revisioned catalogs/areas/proofs, scoped search and resolution, bounded native semantic matching, resumable inventory/origins/verification/reconciliation, paginated PR catch-up and consumed-source revalidation, selection capture before claim/acceptance | Full native Scylla bootstrap has not been validated live; discussion edit/deletion coverage gaps remain explicit; large selections require task subdivision |
| Typed knowledge | Validation-profile, flaky-test, external-documentation and integration-capability evidence; append-only scoped revisions, original proofs, expiry, PR isolation and selective capture/acceptance invalidation; typed named-test scope and issue/attempt provenance for flake evidence, bounded live versioned documentation with historical proof | Broader verification of historical flake formats; knowledge grants no decision or permission authority |
| Integration preflight | [Scoped integration requirements](docs/integration-preflight.md), current authenticated GitHub issue/PR/repository reads, Jira Cloud issue reads and registered HTTPS MCP/plugin reads, versioned documentation and scoped reviewer capabilities, task-local blocking and revalidation. Live verification covers the [Claude source-only workflow](https://github.com/dk-code-factory/dk-workflows-go/blob/main/scripts/live-fixture/README.md#verification-inventory) | Live native source verification beyond the Claude source-only fixture |
| GitHub reads | Numeric identities, complete conversation and nested thread pagination, exact-head checks, native/prose suggestion identities, typed PR/ref lifecycle reconciliation and automatic compatible head/base integration at editing/CI/publication/readiness boundaries | finding-specific edit/push history, native comment ancestry and all approver evidence |
| Alternatives | Purpose/rubric validation, pinned comparison arithmetic, sourced selection, managed per-decision PR stages, historical plan recovery, impact and alignment checks, review and fix handoff, required development semantic children with native receipts/checklists, immutable history/PR linkage and explicit requirement reassessment | Publication reconciliation and decision rendering |
| Validation profiles and execution | Default CI/scoped precedence and original sourced constraints. Exact Go selections with necessary compilation and resource freshness. Fixed Go build/suite/format-check/vet and offline locked Cargo build/suite adapters. The shared controller/SDK broker records execution intents and receipts bound to tree, tool, environment and arguments. It bounds output, joins cancellation and reconciles uncertain effects without replay. Managed development runs local regression repair and exact published-head CI push–wait–repair rounds. Native executable tools remain disabled. | Additional verified project adapters, exact Cargo test selection and OS isolation of project code |
| CI | Exclusive observer, retained deadlines/extensions, no-check grace, exact-head poller and pure proof-based classifier; development implementation admission and source-effect gates with protected-check obligations, latest workflow/job attempts and retained round ownership; bounded failure evidence, focused managed repair/commit/leased-push and actual-attempt reruns, remote source-bound formatting patches; scoped issue-backed Go flake discovery and live attempt revalidation for bounded reruns without treating a failed check as successful; clean incoming-review fork execution approvals with unique head association and send-once recovery | Non-Go named-test formats, configured exception store editing, resolved-candidate approval evidence, default full review orchestration and live integration evidence |
| Feedback | [Read-only inspection and planning](docs/feedback-finalizers.md), original finding revisions and commit ancestry, equivalent thread routing, verified per-comment answers with source attribution and separate resolution | Publication of incoming review proposals and specialized recovery |
| Publication | Durable journal for explicit metadata edits, replies, reviews, review requests, answered-thread resolutions and separately authorized merges. Current permissions, scoped decision gates, lifecycle checks, numeric attribution and read-only recovery. Managed feedback publication, reviewed suggestion commits and opt-in web finding dismissals retain their own proofs. Authorized managed readiness and re-draft use the same journal | Automatic reviewer discovery for publication, partition creation and specialized recovery |
| Managed workspaces | Opt-in immutable request admission into task-owned native Git branches/worktrees, creation/restart/clean-deletion recovery, exact file/index ownership receipts, per-task five-kind edit intent/observed receipts and read-only reconciliation before admission, receipt-derived foreign exclusions across later edits/integration/conflict repair; automatic ancestry/three-way integration, dirty overlay preservation, bounded independent conflict repair, selective reuse and read-only recovery; permission-bound journaled integration-merge pushes with exact existing-ref leases and descendant-only updates | Submodules and unsupported file resources fail closed |
| Commit preparation | [Read-only change and series inspection, prose handoffs and native policy guidance](docs/commit-preparation.md), development-owned private-index staging, native grouping/messages, configured whole-series size/message/trailer/grouping checks, exact ref/index recovery and separately permitted bounded splits/grouping with tree/author/trailer mapping | Merge-topology rewrites and non-UTF-8 inspection |

Offline compatibility tests check all bundled skills at preflight and exercise the default fix and review graphs with a configured ordinary reviewer and simulated external effects. Managed PR alternatives use the live PR store for both routes. A direct `dk-pr-review-alternatives` request needs an `alternatives_request` JSON file with `origin` set to `user`, the canonical skill, source, and the original request ID and instruction in `id` and `instruction`. Development uses its own pre-PR issue assessment. A custom bounded semantic analysis plan is available in `examples/analysis-plan.json`. Bundled prose/drafting guidance can be assigned as a semantic leaf, but this is not a completed port of each corresponding upstream workflow.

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
