# dk-workflows-go

A standalone Go workflow runner built on [universal-ai-sdk](https://github.com/dkropachev/universal-ai-sdk). Go owns routing, configured task order, concurrency, retained state, validation, CI polling and publication bookkeeping. Native Codex and Claude processes perform assigned semantic work.

An opt-in [selected knowledge cache pilot](docs/knowledge-cache-pilot.md) uses
the SDK's typed datasets to deliver already validated repository knowledge through
pinned read-only tools. Inline delivery remains the default.

**This is a partial port of dk-workflows, not yet a complete replacement.** The default fix and review plans require a configured ordinary reviewer. Managed PR actions also require the corresponding store, workspace, evidence and permissions. An unavailable controller is never handed to a model to improvise. [FEATURES.md](FEATURES.md), [upstream/coverage.json](upstream/coverage.json) and the generated [source inventory](upstream/inventory.json) distinguish implemented portions from remaining work.

Production workflow helpers are Go. The runner never starts Python, Node, JavaScript adapters, shells or model subprocesses to perform helper logic. Its direct subprocesses are native `git` and `gh`, plus closed Go-owned project recipes using `go`, `gofmt` and `cargo`; the SDK owns the pinned official model binaries. An AST test enforces this process boundary. Upstream Python files are not bundled or executed.

The [local service](docs/service.md) provides a private CLI and MCP queue. The [operator policy](docs/service-policy.md) describes service presets, per-repository limits and revocation.
See the [production qualification report and trial protocol](docs/qualification.md) for outstanding coverage and live evidence requirements.

## Codex and Claude Code plugin

The repository is also a `dk-workflows-go` plugin for Codex and Claude Code, with the 29 upstream entry names plus `dk-repo-decisions`, `dk-validation` and `dk-develop`. Each skill only submits the original request to the local Go MCP server and waits for its result. The host agent does not route PRs, run stages, spawn reviewers, read workflow configuration, repair state or publish changes. Go performs those operations where implemented and reports unsupported controllers as blockers. Installing the plugin does not turn the partial port into full upstream parity.

Install the matching platform archive from [Releases](https://github.com/dk-code-factory/dk-workflows-go/releases), put its `dk-workflows` executable on your `PATH`, and prepare/login to a private runtime as described below. Set `DK_WORKFLOWS_RUNTIME` in the host's environment if using a non-default runtime directory; the default is `XDG_DATA_HOME/dk-workflows-go/native` (or `~/.local/share/dk-workflows-go/native`). Optional `DK_WORKFLOWS_MODEL` selects an explicit default model. Provider-specific plugin wiring defaults to Codex in Codex and Claude in Claude Code; explicit saved/invocation agent settings still apply.

For Claude Code:

```text
/plugin marketplace add dk-code-factory/dk-workflows-go
/plugin install dk-workflows-go@dk-workflows-go
/dk-workflows-go:dk-pr-iter https://github.com/OWNER/REPOSITORY/pull/NUMBER
```

For Codex:

```sh
codex plugin marketplace add dk-code-factory/dk-workflows-go
codex plugin add dk-workflows-go@dk-workflows-go
```

Invoke a skill such as `$dk-workflows-go:dk-pr-iter`. A local checkout or extracted archive includes `.agents/plugins/marketplace.json` and `.codex-plugin/plugin.json`. The upstream `dk-workflows` plugin may remain installed; this plugin has its own identity and does not fall back to it.

Both manifests start `dk-workflows plugin serve` directly through stdio, with no shell bootstrap, Python or JavaScript helper. Restart the host after installing/updating the executable so the MCP server uses the new binary. Plugin files and the binary must come from the same release. macOS supports deterministic controllers; native model leaves still require the SDK's Linux bindings.

The MCP interface is `start_workflow`, `workflow_status`, `wait_workflow`, `cancel_workflow`, `resume_workflow`, `answer_workflow`, `inspect_setup`, `link_development_pr` and `list_workflows`. Supply the original request, absolute checkout directory and optional explicit `pr`, `options`, `agent`, `validation`, `reuse_contract` and structured `inputs`. The Go frontend extracts an unambiguous PR URL when it is present only in the original request. Natural-language configuration/preference admission is not ported; those entries require an explicit structured `inputs.action`. Empty or explicit inspection/list requests can use the available read controllers. Read-only leaves use the same scoped configuration, native receipts and retained task claims as `run`. Explicit [suggestion actions](docs/review-suggestions.md) support reviewed commits with CI observation and explicit finding dismissal; [Authorized PR actions](docs/pr-publication.md) use an explicit publication request and the existing recovery journal.

The Go server owns a FIFO queue with one workflow active at a time and the normal leaf concurrency within that workflow. Waiting cancels only waiting; use `cancel_workflow` to cancel accepted work. Closing the host cancels queued/running work cooperatively and preserves native receipts. Jobs are retained privately under `XDG_STATE_HOME/dk-workflows/v2/plugin-runs`, alongside the existing task namespace. Another session can inspect them; an active record whose owning server has disappeared becomes `interrupted`, never replayed automatically. After an uncertain start response, inspect `list_workflows` before submitting another request. Existing configuration, budgets and original results are not moved or reset.

`dk-workflows develop --input request.json` and the thin `dk-develop` skill admit
GitHub issues and plain-language requests before a PR exists. Both use the same
retained workflow IDs and status/list/resume controls. Admission exposes the
original instruction, source identity/version, line-sourced criteria and scoped
authority. With a prepared runtime and explicit native model, Go runs required
purpose assessment, whole-problem comparisons and sourced selection before its
implementation boundary. Missing native setup and unresolved choices remain
explicit blockers. Local association of an eventual verified PR preserves the original
request and existing task history, including explicit originless repository binding.
Paged listing also recovers older requests whose original IDs were lost.
Preparation failures retain routing IDs for status/list inspection; missing accepted
envelopes remain non-resumable uncertainty and never reset existing history.
Managed implementation now runs after verified alternatives in an owned workspace,
with durable source-effect receipts and read-only interruption reconciliation.
Original explicit authority can publish the first branch and verify its open
draft PR, with interruption recovery and compatible head/base integration. The
manager retains that association before automatically running the configured
`dk-pr-iter` ownership route, tasks and finalizers under the original workflow ID.
Incomplete or unavailable selected work keeps the PR draft. The [managed
development guide](docs/development-workflow.md) shows local and CI requests,
setup, scoped decisions and recovery. See [development request
fields](docs/development-requests.md) for the retained admission and PR association.

Scoped human-decision gates can be supplied as `decision_policies`, including
structured path/change-kind rules and sourced semantic interpretations. Accepted
gates preserve original request/preference/decision authority across restart and
settings precedence. Ambiguity creates one private scoped clarification; an
explicit `answer_workflow` clarification resolves interpretation. For an action
question, `permit:true` separately grants permission for its exact boundary,
paths, content/modes and consumed evidence; it never resumes the run. Independent
read-only native assessments establish semantic applicability and cannot grant
human permission. The shared gate protects enabled source edits, source-writing
callbacks and suggestion publication; unrelated eligible work can continue. See
[decision policies](docs/decision-policies.md) for the controller contract.
Status, wait, list, answer and resume return stable private `decision_reports`
with the proposal, sourced rule, consequences, options and exact answer scope.
Accepted answers retain immutable original user text and references across
restart. `develop answer --id ID --input answer.json` supplies the same scoped
answer through the CLI; explicit resume remains separate. Changed applicable
evidence requires a renewed answer, while unrelated eligible work can continue.

Use `resume_workflow` with the retained `id` to continue the accepted request. It accepts no replacement instruction, options, checkout or permissions. Repeated calls while queued/running return that same run. After success, completed work stays retained; runs with captured semantic work or live CI/feedback gates re-enter the accepted run to validate consumed evidence before returning results again. A failed task without an active native claim requires explicit `retry: true`. Recovery instead requires the matching retained managed-native `recover` claim ID; an arbitrary recovery string cannot authorize a retry. A verified native terminal write can finish its checkpoint without another attempt; a retained pre-admission entry reference can continue an already authorized admission. Neither case treats missing post-admission evidence as permission to replay. Retries consume the existing PR task allowances; non-PR semantic tasks retain the configured retry ceiling (one by default) in their lifecycle record. New descendants do not consume a sibling's retry. Interrupted non-PR native work and mutating deterministic controllers remain blocked until their native/external effects can be reconciled; supplying a recovery string does not authorize their replay. Legacy runs without lifecycle checkpoints remain inspectable and cannot be resumed automatically.

Retained states are `queued`, `running`, `blocked`, `succeeded`, `failed`, `canceled` and `interrupted`. Explicit continuation moves blocked/failed/canceled/interrupted work back to the queue without replacing completed task outcomes. Cancellation persists a whole-workflow stop before signaling active work. If that persistence fails, cancellation still signals the owner and reports uncertainty without recreating history; native receipts, uncertain effects and immutable originals remain available. Completed task outcomes are historical evidence. Managed semantic leaves validate their original result/capture/native evidence, and non-PR SDK leaves validate references to their original output and terminal SDK receipt before reuse. Deterministic controllers retain their own checkpoint/journal semantics. The read-only `dk-ci` gate always observes current GitHub checks on continuation, including after polling interruption/cancellation and terminal-output recovery, without rerunning CI or resetting its retained observation deadline or extension. Its dependency projection excludes only controller-owned elapsed/remaining polling counters; head, check/run/attempt, conclusion and policy evidence remain substantive. Missing, pending, failed, canceled, unavailable, skipped or neutral checks cannot supply successful readiness; this gate has no required/optional-check waiver proof. Consumed-input fingerprints must also remain current; historical results cannot establish current CI or publication readiness. Changed accepted assignments, permissions or runtime controls block continuation. Changed consumed evidence returns `needs-refresh` for the affected semantic stage and blocks its dependents while independent completed work can still reuse its originals.

Configured incoming-review plans can now run the `dk-ci-approve` finalizer
before `dk-ci`. After every selected task completes without findings or blockers,
a current reviewer stage grants controller-owned approval evidence. The existing
`permissions.approve_fork_ci` default is true, independent of PR approval or merge
permission. The checkout must be clean at the reviewed head. Source, discussion,
configuration and policy changes block approval. An `inputs.analysis_only: true`
request blocks this mutation; analysis-only callers must also disable the owning
permission. Direct calls with caller-supplied readiness booleans are rejected.
See
[fork CI approval](docs/fork-ci-approval.md) for scope and recovery.

### Validation profiles

Validation profiles resolve broad checks through defaults, user, upstream repository,
repository and explicit request `validation`, in that order. Omission selects CI.
Saved scope JSON accepts a Go-only top-level setting such as
`"validation": {"broad_location": "local"}`; `config` inspection includes the
selected `validation_profile`. `start_workflow` and direct `run` request JSON
accept the same structured `validation` override. `broad_location` accepts only
`ci` or `local`. An optional `constraints: ["no_local_broad"]` adds a binding
restriction; sourced constraints accumulate, so a higher-precedence location
cannot erase an original user restriction. The original request remains retained
as authority for its prose; structured settings do not infer permission from
silence or model output.

Each newly accepted plugin run retains its selected profile, source provenance,
compact consumed-policy hashes and original-request reference. Resume uses those
original values. A relevant policy change revokes affected broad execution
permission with `needs-refresh`; it does not silently select a new mode or renew
budgets. Unrelated settings, uncompiled dependency tests and unrelated recipe changes
do not revoke an unchanged operation. Each accepted operation retains its own
admission and refresh diagnostic; changed original custom recipes cannot be
re-admitted under that authority.
Missing, damaged or newer profile evidence fails closed. Older runs without this
profile remain inspectable but cannot acquire a validation capability by resume.

The CLI wires controller-owned `validation_policy` and selected `run_validation`
tools into ordinary implementation workers. Supply exact accepted Go selections,
for example `"validation": {"targeted_tests": [{"path": "parser_test.go",
"name": "TestRegression"}]}`. Go verifies the named `func TestName(*testing.T)`
from native active-package metadata and source, rejects same-named internal/external
test ambiguity, and constructs a fixed targeted `go test` command; workers select only
its registered operation ID, such as `go-test:parser_test.go:TestRegression`.
Necessary package compilation belongs to that test and never asks for approval
in either profile. Required validation children and finalizers can run inside
configured task plans, including plans with start/both boundary reviews. The engine
privately authenticates generated predecessor, boundary-review, task-report and
selected decision fields. User-supplied or changed fields and extra model tool
arguments do not gain that provenance. Reconstructed plans rederive it from
retained children without replacing original task evidence or allowances. Empty selections, regexes, options, unknown or build-excluded
functions and ambiguous active names are rejected. Admitted compiler inputs are bounded regular files without symlink traversal,
inside the project module or a verified versioned module-cache directory. This
includes active `.go`, `.s`, `.h`, `.syso`, resolved embedded files and recursive
local assembly headers. Active tests belong only to the explicitly selected
package; imported dependency tests and their test-only imports are excluded.
Cached third-party module identities, versions, declarations and actual compiled
resources participate in freshness. Their evidence stays private to the controller
and grants no module-cache read tools to workers. Retained selected-test success is eligible for reuse only with the original explicit `reuse_contract` assertion covering toolchain/runtime and other external test inputs, and known Git checkout visibility without ignored entries. Empty assertions, unknown visibility or ignored inputs preserve historical results but disable warm reuse; they do not prevent fresh targeted execution. Source hashes alone are not complete environment receipts. Broad local builds, suites, formatters and linters remain denied
in CI mode. Registered Go integration recipes must declare read-only, selected-test
or source-write effects; source writes require explicit write authorization,
implementation responsibility and editing permission checks before and after the
effect, including failed callbacks. Failed callback effects remain uncertain;
post-observation failures retain the original error and any returned receipt,
without inventing a receipt or successful effect. Applied bytes remain for
reconciliation. Managed
source writes remain disabled pending edit-effect receipts.

A deterministic `dk-workflows:dk-validation` entry uses the same production broker
without a model. Pass the selections above to `start_workflow`, with
`"skill": "dk-workflows:dk-validation"` and
`"inputs": {"operation": "go-test:parser_test.go:TestRegression"}`. Direct `run`
JSON uses that skill in `invocation` and the same top-level `validation`/`inputs`.
It returns an immutable execution-receipt reference, actual arguments, selected-test
events, compilation/test exit status and separately bounded stdout/stderr. Tests with failed compilation, failure, skip or no recognized
execution cannot establish success. Implementation, selected validation and repair
stay local in both profiles; broad routing still selects CI or local as configured.
Completed deterministic results are historical checkpoints, checked against their
consumed source/selection before reuse; uncertain launches cannot replay on resume.
Unavailable metadata or syntax evidence disables validation execution with an
actionable diagnostic while leaving independently authorized source read/write
tools available. After source repair, call `refresh_validation` with `{}` to
re-admit independently available original selections, policy, recipe authority and
source scope. Unrelated invalid or removed catalog entries do not block other
accepted operations; refresh cannot accept a changed original custom recipe.
Old fingerprints never silently accept repaired bytes. Refresh preserves the
request, permissions, native claims and consumed task allowances.

The narrow Go executor uses a local toolchain, no shell, fixed arguments, disabled
Go workspace/user config/ambient flags, offline module lookup, compilation with cgo disabled,
a two-minute context limit, a 90-second Go test timeout and 64 KB of retained output.
Read-only metadata uses fixed `go list -e -json -deps -test` for that same package,
with a 30-second limit and 4 MB output bound; partial, erroneous or truncated
metadata cannot admit a test. Production SDK preparation and deterministic CLI
admission carry the workflow context into metadata. Cancellation returns its
error and stops later selected metadata launches; genuine source errors still
leave independently authorized repair tools available. Trusted Go callers
should use `Runtime.RepositoryToolsContext`; `RepositoryTools` and the legacy
SDK `Tools` factory remain context-free compatibility entries. Repeated, failed or skipped selected events cannot
be overwritten by a later pass.
It requires a module-root checkout. Ordinary cached third-party modules and
native-resolved embedded resources are supported; module replacements, nested
modules and opaque assembly includes remain unsupported. The fixed module-cache
location is resolved once for metadata and execution, without enabling network
lookup or worker cache-read tools. Cached legacy archives may omit an extracted
`go.mod` when Go supplies the canonical synthesized cached declaration. Both
that declaration and the extracted file's presence or absence participate in
freshness. Standard-library inputs and
recognized Go-generated/toolchain assembly headers remain toolchain inputs, not
claimed complete environment receipts. Selected project test code is executed, so this is not an operating
system sandbox for arbitrary test effects. Native worker shell tools remain disabled.
The same broker also registers fixed broad recipes from project manifests:

| Manifest | Operation IDs | Controlled native command |
| --- | --- | --- |
| `go.mod` | `go-build`, `go-suite` | `go build -o <platform null device> ./...` or `go test -json ./...`, with fixed offline/local-toolchain flags |
| `go.mod` | `go-format`, `go-lint` | `gofmt -l` over captured Go files (check only), or `go vet ./...` |
| `Cargo.toml` | `cargo-build`, `cargo-suite` | `cargo build` or `cargo test`, with `--offline --locked --all-targets` |

Execution receipts include exact retained stdout/stderr byte prefixes as base64
with separate counts and hashes. `output` and `stderr` are bounded UTF-8 views;
explicit flags identify presentation replacements and truncation. Full-stream
counts/hashes, raw truncation and selected-test evidence remain independent.
Historical text-only receipts retain their original bytes and scope.

Use an operation ID in the same `inputs.operation` or `run_validation` interface.
Broad operations require the retained local profile, including every original and
later sourced restriction. CI mode rejects them before launch, including through
already-delivered SDK tools. Exact Go tests and their compilation remain local
without approval prompts. An invocation needs no targeted selection to request
a broad operation. Workers cannot supply executables, arguments, selectors or
operation classifications. Script shims and interpreter wrappers on PATH are
rejected. Cargo configuration overrides/aliases are unsupported, automatic Rust
toolchain installation is disabled, and compilation artifacts use a private
task-state cache outside the checkout. Other tools and exact Cargo test selection
require additional verified adapters; there is no generic executable fallback.
Broad adapters require a regular source tree without symlinks. Exact Go selections
retain their narrower active-compilation resource rules.

Each actual execution first retains an intent in the existing task manifest, then
an immutable result artifact. `validation_receipt` with the original operation ID
returns its latest terminal receipt or uncertain intent. Receipts bind the command,
exact arguments, selections/necessary compilation, native executable hash, full
sanitized-environment identity, observed input-tree digest and consumed-source
digest to the original assignment. Tree observation includes ignored/untracked
files, modes and link destinations without following links; it excludes Git
administrative data and is bounded to 100,000 nodes, 256 levels, 8 MiB per regular
file and 128 MiB total. These digests are evidence, not permission or an atomic
filesystem snapshot. External test inputs and toolchain resources still require
the original reuse assertion, and unchanged unrelated files do not invalidate
selected compilation evidence.

The process and its ordinary descendants share a process group. Cancellation and
deadlines kill that group; bounded pipe draining and a joined wait precede receipt
inspection, with final cleanup after parent exit. Each retained stream is at most
64 KiB and includes total byte count, complete-stream hash and truncation status.
Truncation alone proves no success: exact tests must independently run and pass,
with a successful process and complete required evidence. Cancellation, deadlines,
failed draining, missing selections and failed/skip events never pass. Applied
test effects and terminal receipts survive later source, setup, policy or PR
movement while acceptance remains blocked.

An unresolved intent blocks another launch even after source changes, refresh,
resume or native recovery. Receipt inspection can reconcile terminal bytes written
before a lost manifest update; missing terminal evidence remains uncertain and
never triggers replay. Damaged/newer history blocks recovery without resetting
native claims, originals or allowances. At most 64 explicit executions are retained
per assignment/operation. Historical receipts cannot establish current CI or
readiness. Managed development verifies selected local or CI validation before
marking an authorized draft ready.

Associated development `dk-pr-fix` plans now run bounded finding verification,
managed repair, selected-mode validation and current-source review cycles.
Relevant source/head changes refresh affected tasks under the original cycle and
retry ledger; completed valid siblings and historical start/end receipts remain
retained. Historical reviewers cannot supply current-head code coverage, and
unverified findings, unresolved concerns or missing selected obligations prevent
completion. Interrupted repairs reconcile their original captures and publication
journal before another revision. See [fix cycles](docs/fix-cycles.md) for the
controller contract and offline acceptance evidence. Development checks selected
feedback finalizers and current validation evidence at the
[readiness boundary](docs/development-readiness.md).

Semantic completion requires the controller's scope, evidence, validation and
deliverables checklist. Every item must occur exactly once; completed items need
nonempty source/result references. Native receipts and live CI/publication checks
remain independent requirements. Managed PR leaves retain successful primary
output before checklist acceptance. Explicit continuation performs only the pending
completion check, with at most three submitted rounds and no new primary retry or
review allowance. Check reports remain immutable private artifacts; compact
references bind the original SDK receipt to that task's exact completion round.
Interrupted or uncertain rounds retain their IDs and consumed submission even when
the checklist changes. A proven terminal response that fails report parsing or native execution is retained
as a failed raw check artifact and consumes a submission. Fresh continuation may
use only remaining checks; missing or invalid terminal authority cannot authorize
that continuation. A failed required check blocks dependents; exhausted checks
require a new authorized assignment rather than a reset. A started check with no verifiable
terminal record remains interrupted or uncertain and cannot replay automatically.
After a durable accepted check, a lost workflow response is reconciled from its
original references. Non-PR leaves admitted through Engine's SDK worker require
the complete checklist in their initial output and retain their explicit retry
ceiling. Repository-decision investigators and custom managed definitions use their
own captured semantic/native contracts; a custom definition without `go_checklist`
does not acquire the generated completion contract implicitly.

Checklist evidence applies to its captured primary result and assignment. Relevant
semantic input changes require explicit targeted reassessment with the original
evidence retained; unchanged independent siblings reuse their accepted originals. Historical scheduled
review completion establishes its original run/phase obligation only. It cannot
establish current-source coverage, CI or publication readiness. Checklist-only
contract changes at the task-store boundary request completion-only checking and
retain all prior check usage; unsupported legacy checklist formats remain blocked.
Subject initialization persists a manifest before preparation writes input snapshots.
Missing manifests with retained history, including legacy snapshot-only first attempts,
and damaged reports/receipts or unsupported state are recovery errors. Read-only
inspection never initializes or replaces retained state. No controller infers completion from model success alone. SDK primary evidence must also match the exact original text, native task/handle, terminal cost status, provider/agent identities and captured assignment authority before acceptance or retained reuse. Older SDK host records require the same full receipt and authority checks; explicit generic native-host protocols keep their own validated observation contract.

Managed semantic checkpoint reuse retains the existing cacheability requirements: an explicit model, an original `reuse_contract` assertion covering external runtime/profile/plugin/tool/callback inputs, and no uncaptured ignored checkout entries. Supply `reuse_contract` to `start_workflow` along with explicit model/agent settings; the plugin forwards it to the same `run --reuse-contract` boundary. The accepted assertion is immutable on resume. Non-PR SDK continuation captures the selected effective options, behavior role/guidance digest and prepared inputs as well as executable/source/runtime identity. Unrelated settings do not invalidate that selected work. Its compact receipt references bind the assignment, native task, receipt bytes and original-output hash to the existing immutable `native-results` envelope; missing or damaged evidence blocks reuse and terminal transport recovery. Non-PR continuation capture includes readable cache directories; legacy resource hashes retain their existing exclusions. Missing execution controls, uncaptured inputs or damaged original artifacts block checkpoint reuse and preserve completed evidence rather than rerun a completed task. Scheduled once-per-run reviewer phases retain their existing historical-completion contract and still require validated original capture/result/native evidence.

Bounded configured plans can narrow the normal dependency on all earlier task groups using structured `inputs.task_dependencies`, for example `{"1":["0"],"2":[]}`. Keys and references are zero-based direct task slots in the selected plan; only earlier groups can be referenced. A blocked task pauses its selected descendants while independent eligible tasks continue. The whole workflow stays blocked until every required task completes. Stages can also select their consumed source and named inputs through `inputs.task_bindings`, for example `{"0":{"paths":["internal/parser.go"],"inputs":["head","base","feedback"]},"2":{"paths":[],"inputs":[]}}`. Slots use the same direct-task numbering as dependency selections. Missing selectors consume all available source/inputs; explicit empty arrays consume none. A composite slot passes its binding to its semantic children, including hoisted start/end reviewer phases. Differently scoped reviewer assignments keep separate boundary obligations. Selected directory paths include their contents and expand to exact file paths for repository-decision matching. Missing selected paths remain captured so creation/deletion invalidates the stage. File tools enforce the selected source scope. Selected predecessor results and controller-selected repository decisions remain mandatory inputs; sibling selectors and unrelated catalog generations are omitted from leaf captures. Semantic leaves receive the selected knowledge handoff; unrestricted catalog tools remain on the decision-controller and host-read interfaces.

Managed PR stages refresh consumed head/base/target fields from GitHub before claims and acceptance; explicitly selected `feedback` uses the complete conversation and thread collector. Default stages consume current PR pins; source-local stages can select only their needed named inputs. The feedback controller always reobserves its current evidence. Effective selected options, behavior, executable, model/runtime contract, file bytes/names/modes and selected knowledge still govern reuse. Ignored inputs retain their conservative managed-reuse guard even with a narrow source selection.

Source selections use logical checkout paths, including a symlink root or files and directories beneath it. Captures bind their resolved physical destinations, bytes and membership; listings return logical paths accepted by `read_file`. Targets outside the checkout or inside `.git` are blocked. Managed selected files must also appear independently as regular Git sources: a selected ignored target blocks admission without snapshotting its bytes. Unrelated ignored entries still disable managed reuse. Managed brokers expose only the captured file names; new files require refresh before reads. An absent selected root remains meaningful and admits no readable files.

Changed completed work returns `needs-refresh` without replacing its successful original or reserving another native attempt. Explicit `resume_workflow` with `retry: true` can reassess changed selected sources or consumed semantic inputs and their affected dependents; unchanged siblings reuse their accepted evidence. Governing assignments, permissions, options, behavior and runtime controls must remain unchanged. Managed reassessment shares a durable refresh-cycle identity across affected tasks and sessions and consumes the retained review-cycle allowance. SDK leaves consume their retained local retry allowance. Neither path renews limits; submitted completion checks remain charged across primary replacements, including failed or interrupted refreshes. A reservation survives interruption before native admission; its admitted task can continue from retained authorization, while a newly affected task still needs explicit retry. Unresolved primary claims or interrupted/uncertain completion rounds block reassessment, including after source changes. Obsolete checks that were never submitted can be retired with their original evidence; checklist-only changes use remaining completion checks against the same primary. Changes during native execution retain the active claim, original capture, returned bytes/receipt and consumed budget. Inspect the claim's `stale_result` reference before explicit recovery. Missing/damaged stale originals block recovery. Historical run-boundary reviews remain historical obligations and cannot establish current-head coverage. Publication still checks current authorization and action-specific metadata through its journal; reusable analysis cannot supply those checks.

PR semantic admission and acceptance now observe open/merged state and live head
and target refs, including source-local assignments that omit head inputs. Closure
or merge stops PR work; deleted/inaccessible branches and unavailable APIs block
dependent operations. Head/base movement invalidates consumed pins while unrelated
source-local analysis can keep its original evidence. The historical PR base SHA
(`base`) and live target-branch tip (`target`) are independently selectable inputs;
moving an unselected pin preserves otherwise valid semantic evidence, including
movement between reads within one observation. Lifecycle availability and PR
identity/state/draft checks remain mandatory. Errors retain the underlying failure
alongside their controller disposition and recovery instruction. GitHub can hide a missing ref
behind the same error as denied access, so `branch_unavailable` preserves both
possibilities. Restore access and explicitly continue the accepted request; inspect
retained stale results/claims before recovery. No controller recreates a branch or
reopens/replaces a PR implicitly.

Use [flaky-test evidence](docs/ci-flakes.md) to inspect exact Actions attempts,
collect version-scoped issue proof and understand when a managed CI rerun is
allowed. A verified flake leaves CI failed until a current attempt passes.

CI checks lifecycle before and after every check snapshot. Publication adapters
recheck lifecycle and authorization after durable intent and before dispatch,
then reobserve effects and readiness. Existing comment, review and metadata APIs
have no atomic current-head/base guard; review submissions pin `commit_id`.
Observed post-send changes return `publication_residual_race`: the effect may have
applied and only read reconciliation is allowed. A verified journal receipt records
an observed effect, not current readiness. Unavailable reads cannot return successful
publication/readiness. Changes after the last read remain an unavoidable race.

The runtime's repository write broker checks lifecycle and current repository
write permission before and after each PR write. A race after a local write keeps
the edit and returns `applied-needs-reconciliation` with its receipt. Editing and
readiness gates consume their own current authority. Opt-in managed development
can publish the initial draft, run the configured iteration and mark a verified
current head ready. A later resume can return the PR to draft after its
readiness evidence becomes stale. See
[managed development readiness](docs/development-readiness.md).

Plugin manifests and thin skills are generated in Go from the embedded catalog:

```sh
go run ./cmd/plugin-assets
```

Repository constraints use `dk-repo-decisions` for bootstrap and `dk-pr-decisions` for maintenance. Supported coding/review leaves wait for completed discovery and merged-PR catch-up. The same read service exposes `search_decisions`, `get_decision` and `resolve_decision_context` through MCP and restricted worker tools, and `decisions search|get|resolve` through the CLI. Natural-language queries use bounded native semantic matching when a private runtime and explicit model are configured; deterministic-only searches explicitly report the semantic coverage gap. See [repository decisions](docs/repository-decisions.md) for configuration, scope clauses, proof paging, recovery and verification limits. Typed validation-profile, flaky-test, external-documentation and integration-capability evidence shares the private catalog and scope/proof machinery through `search_knowledge`, `get_knowledge`, `resolve_knowledge_context` and `decisions knowledge-record|knowledge-search|knowledge-get|knowledge-resolve`. Normal coding/review preparation consumes selected evidence with revision/proof/expiry freshness, separate from governing commitments and permissions. See [typed knowledge](docs/repository-decisions.md#typed-repository-and-pr-knowledge) for payloads, PR isolation, paged reads and current evidence limits.

CI verifies generated assets and runs protocol, queue, cancellation, interrupted-state, configuration and preflight integration fixtures. These checks do not claim that every catalog entry is fully implemented.

Tasks can require [scoped authenticated source reads](docs/integration-preflight.md) before native execution. The Go runtime limits reads to the assigned sources and checks access again before using dependent evidence. [Versioned documentation](docs/versioned-documentation.md) adds exact URL, version, content and freshness proof through the same broker.

## Build and inspect

Use Linux or macOS (amd64/arm64) and Go 1.27.5 or newer to build from source. GitHub collection also requires authenticated `gh`. The pinned SDK installs native model runtimes on Linux. On macOS, use the deterministic CLI commands.

```sh
go build -o bin/dk-workflows ./cmd/dk-workflows
bin/dk-workflows catalog
bin/dk-workflows features
bin/dk-workflows config --skill dk-workflows:dk-ci --directory /path/to/checkout
bin/dk-workflows plan --skill dk-workflows:dk-pr-review --directory /path/to/checkout
```

The catalog lists 32 entry configurations; this count does not establish completed workflow implementations. Configuration reads resolve user, upstream, repository and invocation settings in order. Repository identity comes from a supplied PR URL or Git origin, with a local-path fallback; an upstream remote supplies upstream settings. Explicit `--repository` and `--upstream` remain available. Saved aliases, process routes, domain policies and role prompt overrides/appends are read without moving the files.

## Native setup and a leaf run

```sh
bin/dk-workflows runtime prepare --runtime "$HOME/.local/share/dk-workflows-go/native"
bin/dk-workflows runtime install --runtime "$HOME/.local/share/dk-workflows-go/native" --provider codex
bin/dk-workflows runtime login --runtime "$HOME/.local/share/dk-workflows-go/native" --provider codex
bin/dk-workflows run --runtime "$HOME/.local/share/dk-workflows-go/native" \
  --provider codex --directory /path/to/checkout --input examples/leaf.json
```

Use `--provider claude` for Claude and its native login. Explicitly provision `CLAUDE_CODE_OAUTH_TOKEN` for Claude automation; the runner does not copy credentials from global installations. Subscription billing is the default and conflicting API billing configuration is rejected by the SDK. Authentication remains provider-owned. Setup and login are explicit; ordinary unit tests never install runtimes, authenticate or call models.

`examples/analysis-plan.json` shows a bounded custom analysis plan. Full upstream workflow defaults remain in the bundle. Capture rejects paths and names that are not valid UTF-8 and bounds each operation to 100,000 resource nodes and 256 directory ancestors. The repository `write_file` tool accepts regular files up to 8 MiB. It serializes comparison and replacement within each physical parent directory across processes sharing the same private state directory, including case and Unicode aliases of filenames. Native executable tools are disabled for leaves; Go supplies bounded repository listing/reading, selected native skill-file reading, and optional compare-before-write file edits. Every native approval is denied. The resolved consumed skill role is installed as a uniquely named native filesystem/plugin asset, not flattened into the model prompt. Native restrictions currently support Codex and Claude; Antigravity leaves are blocked until equivalent restrictions are verified.

Every native agent has a responsibility role before tools are selected or work is
captured. Reviewer lists assign `reviewer` in every phase, including custom skills
and instruction-only reviewers. Other tasks and finalizers use their own skill's
role rather than inheriting the parent's role. Known editing skills use
`implementation`; drafting and investigation skills have their own roles. Coding
and review roles receive applicable repository decisions automatically.

For an unknown skill or instruction-only task outside a reviewer list, set
`"role": "verifier"` (or the task's actual responsibility) beside `skill` or
`instructions` in the invocation. Saved skill defaults can supply it using normal
configuration precedence. Standalone requests also accept the top-level `role`;
conflicting roles are rejected. Unresolved roles and generic `worker`, `agent`, or
`default` roles cannot start an agent. An unresolved role blocks the whole plan during
preflight. `behavior_role` separately selects a skill's configured prompt variant.
Go controller requests may omit a role because they do not start an agent; every
leaf they dispatch is assigned one. Direct PR leaf editing requires `--write` and an `implementation` role.
Development children receive that capability only from their verified Go controller.

Pass `--pr` to use the contract-v2 per-PR managed task store for leaves; `--write` additionally enables bounded implementation effects. State reuse requires captured inputs, an explicit `--model` (or invocation agent model), validated original bytes and real terminal SDK receipts. CLI reuse also requires `--reuse-contract VERSION_OR_DIGEST`: the caller's assertion pinning all external runtime configuration, profiles, presets, plugins, backend, tool and callback inputs. The default empty contract records results without authorizing reuse; the runner cannot verify that caller assertion. The resolved provider, model, reasoning effort and contract participate in the fingerprint. Implicit model defaults or any ignored checkout entries disable reuse. Use `--fresh` to request new work even when an exact completed result exists. This flag preserves active claims and cycle/retry budgets; same-cycle fresh work still requires `--retry` or a new cycle. Unfinished claims need explicit `--recover`; work is never silently replayed. Cancellation records terminal accounting when available and retains unresolved claims. Managed implementation leaves use journaled `apply_file_effect` for creation, modification, deletion, rename and mode changes; `write_file` shares that broker and requires `expected_mode`. Exact owned outputs can preserve the original task capture after verification. See [implementation effects](docs/implementation-effects.md). Local runs without a PR persist native receipts but do not claim restart/cache parity.

## Repository setup and configuration admission

`dk-workflows setup --directory CHECKOUT` and MCP `inspect_setup` return a read-only
inventory of selected live guidance, scoped configuration availability/provenance,
validation location/recipes, environment requirements and integration gaps.
`dk-repo-onboard` retains a compact reference inventory; live CLI/MCP inspection
expands current source text and effective settings. Structured `dk-config`/CLI admissions
preserve existing scope precedence and source-linked revision history, and reconcile
interrupted writes using exact intent and applied receipts. Native assignments
consume selected guidance and reject affected missing/failed-refresh evidence.
See [setup and admission](docs/setup.md) for payloads, source selection, recovery,
partial inventories and the limits of represented capabilities.

## Existing configuration and state

Reviewer invocations support a Go-only `schedule` field: `each_cycle` (the default,
at each selected reviewer stage), `start` (once before workflow tasks), `end`
(once after tasks and before finalizers), or `both` (once at each boundary).
Set it beside `skill`, not inside the reviewer's `options`:

```json
{
  "skill": "dk-workflows:dk-pr-reviewers-run",
  "options": {
    "reviewers": [
      {"instructions": "Review architecture and scope", "schedule": "start"},
      {"instructions": "Review correctness and regressions", "schedule": "each_cycle"},
      {"instructions": "Review security", "schedule": "both"},
      {"instructions": "Review final test coverage", "schedule": "end"}
    ]
  }
}
```

For fix/review plans, the runner lifts boundary reviewers from selected task-list
reviewer stages. Identical reviewer invocations share boundary work across stages,
including failed dispositions; duplicate stages never grant an automatic retry. Within each
phase, `execution`, `max_parallel`, invocation order and required/optional behavior
still apply. A standalone reviewers-run call runs start, regular, then end phases.
Boundary reviewers must be semantic leaves. Scheduling is rejected on tasks and
finalizers themselves; use the reviewer list. Omitted schedules preserve existing
reviewer task IDs and cache inputs.

Managed PR runs require an explicit `--run` identity for boundary reviewers. Resume
with the same run and request ID: completed phases retain their original reports
despite later source edits, cycle changes or `--fresh`. Their outcomes carry
`historical: true`; these are phase obligations, not current-head review coverage.
Changed governing assignments (instructions, options, model, behavior, runtime or
non-progress inputs, excluding source pins) require a new run. Active claims still require `--recover`;
failed/incomplete attempts retain the normal retry and cycle budgets. A new run
has separate phase entries. Local runs without a PR apply scheduling only within
the current invocation.

Associated development `dk-pr-fix` plans now verify findings, repair confirmed
problems and refresh affected current-source review through the bounded cycle
controller. Standalone nondevelopment plans retain their historical scheduling
contract; end findings block their finalizers. Start and body results reach
boundary reviewers in `review_context`; start results also reach body tasks
through `run_start`. CI and publication checks retain their live gates.

The runner uses the upstream XDG locations rather than an application-local replacement:

| Data | Location relative to the corresponding XDG root |
| --- | --- |
| User/repository settings and preferences | `XDG_CONFIG_HOME/dk-workflows/v2` |
| Task manifests, immutable results and native receipts | `XDG_STATE_HOME/dk-workflows/v2` |
| Publication journal | `XDG_STATE_HOME/dk-pr-skills/v2/operations` |
| CI observations | `XDG_STATE_HOME/dk-pr-skills/v2/ci` |
| Domain policies | `XDG_DATA_HOME/codex-repo-rules` |
| Completion instructions | `XDG_DATA_HOME/dk-pr-iter/completion-prompts` |

Unset XDG roots use the usual home-directory defaults. Relative XDG roots, malformed JSON, unsupported contracts and damaged original results produce errors. Reads do not reset state, restore empty finalizers or migrate history. Tests use isolated roots; development has not migrated your personal workflow stores. Unsupported recovery formats remain blocked. See [task checklists](docs/task-checklists.md) for contract selection, recovery, [review budgets](docs/task-checklists.md#review-budgets) and retained evidence.

Commands include `task prepare|finish|resume|saved-spec|bind|capture|inspect|start|start-batch|native-binding|record|status|progress|result|check|original|check-original|continue|invalidate|reconcile-hooks|reassess`, `preferences list|resolve|handoff|prepare|commit`, `ci evaluate`, and `publication list|show|prepare|reconcile`. Flags describe their JSON file inputs. Publication reconciliation is read-only: a pending/verified operation can be observed, and an unsent preparation cannot be marked dispatched. Use the [standalone publication workflow](docs/pr-publication.md) to dispatch an explicit PR action and reconcile its retained authorization. The bounded `suggestion inspect|dismiss|prepare-dismiss|prepare|commit|reconcile` entry publishes reviewed suggestion commits with an exact branch-head comparison and CI observation. [Suggestion documentation](docs/review-suggestions.md) covers inputs, permissions, session configuration and recovery.

## Verification and delivery

```sh
go test -race -count=1 -parallel=8 ./...
go vet ./...
go mod verify
```

Fixtures cover configuration precedence and role behavior, canonical hashes and existing result bytes, FIFO stage scheduling and cancellation, retained claims/results/budgets, preference matching, complete GitHub pagination, CI deadlines/failure proofs, publication no-resend recovery, and Git final-diff/message accounting. They do not establish full upstream parity.

Testing uses [unit and offline component tests](docs/testing.md). Pure report,
permission and scope rules run directly. Component tests use fake GitHub and
semantic-provider adapters with temporary state; adapter-specific checks retain
local Git and process behavior. Top-level tests run in parallel, and
environment-sensitive components run in isolated child test processes. The suite
never authenticates or spends provider quota.

Tests use only the newest stable Go release. Beta and release candidate versions are excluded. Pull requests use ten nonrace shards on Ubuntu x86-64. Pushes to main, nightly checks, standalone manual CI runs and the upstream compatibility inventory use eight nonrace shards. Each run still executes the complete platform test inventory. Release verification enables the race detector and adds native Linux ARM64 and native Intel and Apple Silicon macOS checks, with four race shards per platform. The complete race suite must pass before a release or prerelease is published. Release archives are built and verified with stable Go. Checks also cover formatting, vet, dependency consistency and native CLI smoke tests. Every pull request builds and verifies all four release archives.

For v0.4.0, the release tag and its `release/v0.4.0` preparation branch require the complete Linux matrix and verification of all four cross-compiled archives and checksums. Native macOS workflow integration validation is incomplete for this version. Other release versions require the native macOS matrix before publication.

Each shard uses an independent runner that discovers the current platform and build-context inventory, then executes its share of the deterministic command plan. Commands within a shard run in order. On Linux, the workflow package splits into groups of up to 12 parents for race checks and 48 for nonrace checks. Multi-round fix and CI-repair parents and measured long source and CI fixtures each run in their own command. Linux race commands use count one, parallel eight and a 240-second limit. Linux nonrace commands use count one and a 120-second limit, with Go's default parallelism. The `linux-nonrace` manifest profile names this flag bundle. The setup and command logs record the actual Go version and architecture.

Native macOS race checks use the same complete-inventory runner with up to 12 workflow parents per group. Each other package has its own command, so serial package execution does not share one command deadline. The `darwin-race` profile runs one package at a time, count one and parallel three, with the existing 600-second command limit. Each race shard has an 80-minute job allowance; command, controller and native execution deadlines are unchanged. The final coverage job reconciles the complete union rather than treating one shard as the full inventory.

Discovery uses the selected race mode, and each command has the corresponding wall bound. A shard fails on command failure or missing or duplicate assignment, execution, or terminal evidence. A final CI job compares the inventories and verifies that the shards covered every planned command and top-level test exactly once. Dynamic subtests and fuzz seeds execute through their selected top-level parent, with Go's usual parallel-test rules. Per-command logs, dispositions and manifests are retained for every partitioned run attempt. The isolated runner checks can be repeated with `python3 scripts/test_ci_go_tests.py --report-dir /tmp/new-ci-fixture-report`.

The real offline Cargo smoke parent executes first on its runner. Its test allocates 60 seconds for actual offline compilation inside the controller, below the two-minute production governor. A separate blocked-Cargo fixture proves a four-second caller deadline, joined parent and child cleanup, terminal receipts and inspection without replay.

Compilation caches follow Go source and embedded contract inputs, so prose and workflow edits can reuse the same cache. Tests still execute on every run; compilation cache hits do not skip validation.

Download binaries from [GitHub Releases](https://github.com/dk-code-factory/dk-workflows-go/releases). Each release contains the CLI, both plugin manifests, marketplace catalogs, thin skills, documentation, examples, feature status and license:

| Platform | Archive |
| --- | --- |
| Linux Intel/AMD | `dk-workflows-go-linux-amd64.tar.gz` |
| Linux ARM64 | `dk-workflows-go-linux-arm64.tar.gz` |
| macOS Intel | `dk-workflows-go-darwin-amd64.tar.gz` |
| macOS Apple Silicon | `dk-workflows-go-darwin-arm64.tar.gz` |

Verify downloads against the release's `SHA256SUMS` using `sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS (download all four archives for the complete manifest check). Extract your archive and place its `dk-workflows` binary on your `PATH`. macOS binaries are not Apple Developer signed or notarized. Native model runtime support remains Linux-only; a macOS CLI release does not expand the SDK's provider bindings.

Maintainers publish a release by pushing a version tag after merging its code:

```sh
git tag v0.4.0
git push origin v0.4.0
```

Regular CI tests on Ubuntu x86-64. The release workflow adds native Ubuntu ARM64 and macOS Intel and Apple silicon checks, with the v0.4.0 macOS exception described above. It builds and checks the four archives in a separate CI job and publishes the verified archives and checksums only after the full release matrix passes. Tags containing a hyphen, such as `v0.4.0-rc.1`, publish as prereleases. Release creation verifies that the tag exists; failed checks prevent publication. To check packaging locally with Go, Git and Python 3, run `./scripts/package-release.sh dist` followed by `./scripts/verify-release.sh dist`. The verifier opens the installed MCP entry points and runs offline development admission and continuation from the host archive.

Weekly compatibility reports read upstream source as data; they do not execute its scripts or automatically upgrade the supported contract.

The reference is pinned to upstream `b03a82cf6972ae2789c52f18257cb0dc6d22c0d6` (5.17.1). Refresh the inventory using Go:

```sh
go run ./cmd/source-inventory --source /path/to/pinned/upstream \
  --coverage upstream/coverage.json --output upstream/inventory.json
```

Use `--candidate` to inspect another revision without declaring it supported. Source hashes and symbol names are an inventory, not a semantic compatibility certificate. Bundled reference assets retain the upstream MIT license.

## Isolated request workspaces

`start_workflow` accepts `"managed_workspace": true` for a bounded workflow that
needs an isolated checkout. For example, submit `dk-code-simplify` with its original
request, checkout `directory`, and this flag. Go keeps the accepted checkout and
request immutable, pins its committed HEAD, and runs the selected workflow in a
separate worktree on `dk-workflows/<run-id>`. Status identifies that branch. The
worktree and private ownership ledger live at
`XDG_STATE_HOME/dk-workflows/v2/managed-workspaces/<run-id>/checkout` and its sibling
`workspace.json`. The source checkout's staged, unstaged, untracked and ignored
files stay in place and are never imported. Repository/upstream configuration
resolves from the accepted source checkout, including saved path scopes without
an origin; execution and source capture still use the managed worktree.

Managed workspace calls reject ambient Git repository/index/object/config routing
overrides, including `GIT_INDEX_FILE`, before inspection or ownership mutation.
Clear those overrides before starting or resuming; the controller does not change
the process environment or silently apply different routing to reads and writes.

Resume the same run with `resume_workflow`; do not submit another start to recover
it. Recovery reconciles branch/worktree creation and retains the same assignment,
branch, ownership receipts and existing task allowances. A deleted clean worktree
can be recreated on its original branch. Missing owned effects, previously
observed foreign changes, changed history, collisions or damaged/missing ledgers
block ordinary recovery and preserve the remaining evidence. Recovery does not stash,
reset, clean, force-remove dirty worktrees or discard branches.

Ownership gates compare native Git index entries and all working file hashes,
including Git's owner-execute bit, symlink targets, rename endpoints and ignored
files. Effective staged-diff evidence detects intent-to-add changes even when the
index's object/mode/stage listing stays equal. Workspace ledger schema 2 requires
this evidence; older ledgers or missing staged evidence block recovery while
preserving existing owned history.
Controllers check admission and acceptance as well as CI, staging and publication
boundaries. A directory alone never establishes ownership: only exact controller
before/after effect receipts can add owned changes. Foreign/concurrent edits remain untouched. Managed PR admission routes disjoint
foreign work through the integration controller; it does not grant ownership. Repeated observations detect changes across the
reads; they do not lock out unrelated Git processes or writers. Each later effect
must repeat its checks immediately before and after the operation.

This opt-in admission also supports managed development implementation after
verified issue alternatives. Source effects use durable task intents and observed
receipts before entering the workspace ownership chain. Interrupted application
is reconciled by reads before workspace admission. Owned commit preparation and
explicit initial draft publication have their own controller boundaries. Linked PR workspaces
integrate compatible external head/base changes at editing, CI, publication and
readiness boundaries, with scoped conflict repair and journaled integration-merge
pushes under original permissions. See [external integration](docs/external-integration.md)
and [implementation effects](docs/implementation-effects.md). Submodules, unsupported file types, non-UTF-8 paths and
files over 64 MiB fail closed. The controller bounds its inventory to 100,000
files; ordinary fixtures use native temporary Git repositories and no providers.

Owned development edits now pass through [commit preparation](docs/commit-preparation.md)
before the draft boundary. Go stages through private indexes, validates the whole
series and journals exact ref/index outcomes. Separately authorized bounded
rewrites preserve the intended tree and original author/trailer mapping.

Managed development CI observation now diagnoses failed Actions jobs and dispatches
focused repairs. It collects up to eight failed jobs, 16 KiB per log and 64 KiB
of logs in total, plus named failed steps and bounded artifact references. The
native diagnosis must cover each failed check; unavailable logs, unknown failures
and unsupported external checks leave private recovery details and an incomplete
workflow. No flake classification waives a check.

Go admits at most three repair/rerun rounds per original development request,
further restricted by the owning fix workflow's `limits.review_cycles`. Changing
heads, observer tasks or sessions preserves consumed rounds. Repairs use managed
source effects, semantic commit preparation and journaled descendant-only pushes
with an exact old-ref lease. Each resulting head is observed again through the
round controller. A rerun targets one failed workflow and records its actual next
attempt; uncertain sends only permit read reconciliation. Compatible descendant
heads prove the original push by fetched ancestry; complete native lease rejection
proves no effect before ordinary external integration resumes. Earlier iteration work
that consumed an older head still requires fresh evidence before readiness.

CI can upload a `dk-format-patch` ZIP containing one `format-patch.json`:
`{"version":1,"head":"<source commit>","tree":"<source Git tree>","effects":[...]}`.
Effects use the managed `modify` contract: path, original SHA-256 and permission
mode, replacement content and unchanged mode. The controller verifies the source
commit/tree, regular-file blobs and modes, then gates the owned effects and tests
the new pushed head in CI. Archives and decoded patches are limited to 1 MiB and
64 files. This repository's CI generates that artifact with the Go
`cmd/ci-format-patch` helper; the CI-assigned formatter does not run locally.

Managed associated fixing now coordinates actionable feedback in inline threads,
review bodies and general comments through the existing focused repair loop.
Answers need independent verification. Selected finalizers carry their own
current-input proof, including full-series commit assessment. The scoped fixing
publisher consumes verified answers and description fields through the retained
journal; thread resolution additionally needs its own permission and an observed
verified reply. Own metadata/reply effects refresh affected decision maintenance
under its original task and allowances before iteration acceptance. Unchanged
siblings reuse their originals on restart. See
[feedback and selected finalizers](docs/feedback-finalizers.md) and
[managed development readiness](docs/development-readiness.md).
