# Deterministic Go workflow runner

The opt-in selected knowledge cache derives an SDK `data` dataset from the exact
controller-validated knowledge projection. It changes native delivery, keeping
authoritative stores, consumed-input captures, task allowances and live source
checks intact. One content-addressed key serves identical projections across
workflows; each native session owns pinned reader access and closes it after
settlement. Configuration inspection describes delivery without opening a store.
See [the pilot contract](docs/knowledge-cache-pilot.md).

This describes the target architecture. [FEATURES.md](FEATURES.md) and [upstream/coverage.json](upstream/coverage.json) record the implemented scope and remaining ports; unavailable controllers fail preflight.
The [managed development guide](docs/development-workflow.md) describes the
supported setup, request-to-ready path and recovery.

The executable owns routing, configuration resolution, task graphs, ordered and parallel execution, result validation, retries, retained budgets, cache freshness, CI polling and publication state transitions. Model agents are workers for semantic assessment, review, verification, editing and drafting. A model cannot advance a workflow, grant itself authorization, reset a budget or assert that an uncertain write succeeded.

This is a standalone runner built on universal-ai-sdk, explicitly replacing upstream's existing-session execution boundary. Upstream assets under `upstream/` are a pinned compatibility reference, not executable runtime dependencies. Production code does not invoke Python or JavaScript. Native providers keep their own internal agent loops and skills. Unsupported native evidence remains incomplete; prose assertions cannot manufacture independent execution evidence.

Settings retain the upstream XDG locations and precedence. Read defaults, user, upstream repository, repository and invocation options in order; arrays replace and objects merge. Preserve existing domain-specific policy stores. Report malformed/newer configuration without falling back to an empty scope. Inspecting settings never mutates them. One effective resolution reuses its already validated scope snapshots for options, routes and validation policy; later resolutions read fresh scope bytes. Configuration edits use explicit request records and atomic writes.

Retained state keeps the contract-v2 subject/task identities and Python-compatible canonical JSON hashes. Claims, immutable original reports, attempts, input fingerprints, completion checks, publication intent/receipts and bounded allowances avoid repeated paid work and uncertain external effects. Never reset unknown/damaged manifests or discard completed siblings. Changed governing inputs invalidate only affected work; current publication and CI checks remain live. New runner metadata must not overwrite legacy fields. Native execution records carry real SDK task identities and terminal results; historical evidence formats require validation before reuse.

Go controllers build input fingerprints from selected skill/config/rules, exact Git content, relevant feedback and task dependencies. Capture before claim and before accepting results. Resources are hashed from bytes, names, executable bits and symlink destinations. Capture sharing is command-local. Resource traversal shares a 100,000-node budget across each capture command and limits ancestry to 256 directories, including acyclic symlink expansion. Paths and resource names must be valid UTF-8 so JSON preserves their identities. Admitted resources retain their existing fingerprints. The repository `write_file` tool holds a physical parent-directory lock in private state across comparison and atomic replacement. Device and inode identity lets path aliases share a lock without depending on the replaced file inode; sibling entries conservatively serialize too. These lock files contain no workflow records; stable inode ownership prevents separate processes from discarding verified edits. New agent instances are fresh conversations; message follow-ups retain their instance until closed. Global concurrency uses the SDK limit. Interrupted work is not silently replayed.

Publication has four states: prepared, pending, verified and not_applied. Persist pending intent before the send. An uncertain send only permits read reconciliation. Every action rechecks current authorization, exact head/base and action-specific prerequisites. A receipt never grants future permission. Read-only/native agent roles cannot bypass these Go boundaries by invoking shell-based GitHub writes; provider tool capabilities must enforce the selected role.

No real user state is migrated or modified during development. Tests use isolated XDG directories and offline Git/GitHub/model fixtures. Exact-format fixtures and cross-process reopen tests establish compatibility. Native spending evidence remains separate from fixture correctness; no API dollar savings are claimed without measurement.

Explicit suggestion actions use the existing publication journal, authorization
resolver and CI observer. The caller supplies a reviewed assessment and message;
Go captures original comment identity and current PR/branch context, verifies
original blobs and publishes one conditional `createCommitOnBranch` mutation.
Native blocks can supply ordinary right-side replacements; prose and ambiguous
blocks need explicit edits. Only the PR head branch changes; the local checkout
and index remain untouched. CI then observes the new commit before the action
can report complete. No automatic reply, thread resolution or review dismissal
is implied.

The existing journal retains the exact replacement payload, source snapshot,
original blob identities and commit receipt. Original file bytes remain
derivable from pinned Git objects and are not duplicated. This avoids another
paid semantic assessment and duplicate publications after a lost response; no
new state namespace or result cache is added. Source edits, reviewed file/head,
branch, target tip, actor, authorization and validation-policy changes invalidate
an unsent preparation. Uncertain sends reconcile without another mutation,
including after CI cancellation. Observed commits verify parent, message,
author, file set, blob contents and modes; later PR changes leave historical
receipts intact without granting current readiness. Offline fixtures establish
these recovery properties, not measured native API dollar savings.

Finding dismissal uses GitHub's internal automated-review-comment web resource
through an explicitly supplied host-bound session, a fresh fetch nonce and an
opt-in owning permission. The adapter binds the UI resource to the original REST
comment and the same gh actor. Cookies and nonces remain transient. The existing
journal saves approved reason/source/finding identity before PUT and reconciles
lost responses without resend. Retained structured controllers reenter this journal
instead of returning cached readiness; standalone unstructured feedback retains
its native capture and completion boundary. Readback verifies state, enum and actor; exact
explanation readback is unavailable and is explicitly unverified. Missing UI data,
permissions or session access fail closed. No-session requests report incomplete
without writing. See [suggestion interfaces and limits](docs/review-suggestions.md).

Every native launch has a resolved responsibility role. Reviewer controllers set
`reviewer` for each selected reviewer in every phase. Other tasks resolve their
own explicit invocation role or known skill responsibility; parent roles are not
inherited. Unknown skills and instruction-only tasks need explicit roles unless
their controller supplies one. Preflight checks the full selected graph before
work begins, and capture and SDK entry points validate direct callers too. The
same role reaches tools, prompts, SDK agent names and retained input fingerprints.
Repository-decision selection uses these roles rather than skill-name matching.
Go-only controller envelopes may omit roles because they never start agents.

Configured external PR reviewers use the scoped integration registry and a fixed
HTTPS review protocol. A read-only access observation precedes selection. The
managed task retains one dispatch marker and observed handle in the existing
claim and attempt, so recovery can read the same job without another charge.
The terminal receipt binds the authenticated identity, exact PR and Git
revisions, original request digest and immutable output. It enters the existing
result envelope and completion gate. Optional omissions never establish
coverage, and external findings still go through independent verification.
The broker sends only the selected review instructions, registered options,
bounded path selection and original identity and source pins.

Reviewer schedules are a Go-only overlay on the pinned invocation schema; bundled
upstream reference files stay unchanged. A reviewer may run at each selected
review stage (default), once at run start, once at run end, or at both boundaries.
The fix/review planner extracts distinct reviewer stages from its task list and
runs boundary phases before tasks and before finalizers. Identical reviewer
invocations share boundary work even across different stages. Each boundary has its own
task identity based on the reviewer's first declared slot, pinned before any stage
executes. This identity also applies when an earlier optional stage stops before
reaching that slot. Duplicate stages share failed dispositions and cannot grant
an automatic retry. Sequential/parallel ordering, capacity and required-work gates still
apply. Ordinary review stages keep their original IDs and input captures when no
boundary reviewers are selected. Boundary reviewers are semantic leaves so nested
workflows and deterministic handlers cannot escape the phase accounting.

Managed boundary task IDs include the run identity. The existing task entry keeps
one `go_reviewer_phase` marker (run plus governing-assignment digest), alongside its
existing original result, source capture, native evidence, claims and attempts.
Completion and marker retention use the existing atomic manifest transaction;
there is no second completion journal or duplicated report. A fresh session checks
this marker and validates the immutable result, original source capture and native
receipt before skipping the completed phase. This small marker avoids repeating a
paid reviewer after body edits or restart; expected avoided review cost exceeds
hashing and loading the existing evidence. Offline tests establish behavior, not
measured API dollar savings.

The freshness boundary is deliberately the run-phase obligation, not current-head
coverage. Source pins and predecessor outputs may evolve without rerunning a completed
phase. Governing assignment, behavior, execution identity, binary/resources and
non-progress input changes require a new run; damaged evidence blocks reuse.
Dependency projections omit execution-only reuse changes recursively in engine
aggregates, including ordinary reviewer aggregates and finalizer inputs. Native
leaf extension fields remain substantive report data. Original reports and existing
task keys stay intact; substantive predecessor output still invalidates affected
work. This adds no durable state and avoids repeated paid downstream work after
unchanged fresh-session reuse.

Phase outputs are always marked historical, including their first delivery, so
later resume does not alter dependent input fingerprints merely because a phase
was skipped. They cannot establish fresh CI/publication coverage. Unfinished
claims require explicit recovery and failed/incomplete attempts consume existing
retry/cycle budgets. New runs get separate entries and ordinary leaf cache keys
remain untouched. Local non-PR calls have invocation-local scheduling only.

Managed associated development fix plans consume end findings through the bounded
verification/repair controller described below, while completed boundary
obligations remain historical. Other plans still return incomplete on end
findings before finalizers. Scheduling itself adds no controller or publication
permission; unverified findings remain blockers in every plan.

Repository decisions use a separate repository subject and immutable private snapshots. PR subjects and existing task keys remain unchanged. Areas have versioned behavioral boundaries; evidence spans never become scope selectors implicitly. Clause restrictions combine with AND, clauses combine with OR, and explicit conditions remain unevaluated until task context establishes them. Coding/review leaves wait for coverage and catch-up, then capture the selected projection before claims and acceptance. Projection hashes include empty selections and omit unrelated catalog generations.

Discovery and maintenance are Go controllers. Fresh native investigators use isolated directories, broker-only evidence tools and serialized context admission. Tool responses are at most 8 KB, initial delivery targets 48 KB, and total controller-delivered context reserves 8 KB of the 60 KB ceiling for output. Provider-internal context is opaque. Failed/budget-limited investigations retain claims, immutable evidence and coverage; no host fallback can mark them complete. [Repository decision documentation](docs/repository-decisions.md) records the implemented interfaces and live verification limits.

Managed workers consume an explicit recovery ID when the store validates and
replaces its matching claim. Completed prefix investigations can reuse their
receipts; later batches, phases and PR tasks run without the consumed ID. This
start transition is serialized and shared across contextual investigator copies
and the following PR worker. Admission is released before native execution.
Caller options stay immutable; the existing store still owns claims and
retry/fresh allowances. No new durable recovery state is added.


Retained plugin requests now use the engine's task admission boundary. Workflow
states are queued, running, blocked, succeeded, failed, canceled and interrupted.
Only explicit continuation returns a stopped/blocked/interrupted request to the
queue. Historical success remains retained; an explicit continuation reobserves
live CI gates before claiming current readiness. The owner lock serializes
continuation across servers. Cancellation attempts to write the stop before
signaling the runner and still signals on persistence failure; each new task
checks the stop under the control lock. Active work may still return receipts;
its result cannot overwrite the stop. Interrupted mutation controllers and non-PR native work cannot replay without
a supported reconciliation path. The read-only CI observer can explicitly resume
its existing window without replaying native work or mutations.
Managed native recovery still validates the existing claim and consumes its
original run/cycle allowances. Retry flags apply only to tasks with prior
attempts; newly eligible descendants remain initial work.

The existing plugin-runs namespace retains one control record with the accepted
assignment/execution digest, per-task admission digests, consumed local retry
counts and immutable outcome references. Native originals/claims/budgets stay in
the original PR manifests. Normalized outcome artifacts supply completed sibling
results without another native call; the control record contains no transcript,
rendered status or settings snapshot. Failed-attempt references remain available.
Expected avoided work is reconstruction of completed semantic assignments and
uncertain launches after restart. Offline fixtures verify skipped execution and
preserved bytes, without establishing measured API dollar savings.

Admission digests pin the configured request and permission/runtime controls.
Before completed semantic outcomes are reused, managed capture (or a non-PR
checkout/execution digest) must match and its original reuse eligibility must hold.
Managed reuse also validates the original capture, immutable result and native
receipt through the existing task store. Missing explicit model/runtime contracts
or ignored inputs prevent reuse, even when captured hashes match. The plugin
accepts the existing caller reuse-contract assertion only with the original request.
Scheduled reviewer phases retain their separate historical assignment identity and
validate original evidence without treating it as fresh source coverage. Changed consumed inputs invalidate affected stage admission and its dependents
without overwriting originals or silently renewing budgets. Scoped source/input
selectors preserve unrelated completed siblings. External PR lifecycle
reconciliation is a live controller obligation, separate from semantic reuse. Completed outcomes are historical on first
and subsequent delivery; live CI/publication obligations retain their separate
gates. A missing/damaged outcome or control record blocks recovery. Legacy plugin
records without checkpoints are inspectable without automatic replay.

Configured task_dependencies can select earlier direct task slots. Selection is
validated before work; execution derives pending descendants from incomplete
required predecessors and continues independent eligible tasks. Composite
progress is derived from child results. A final immutable output reference closes
the gap before the transport envelope is saved, avoiding controller replay if the
process disappears after success.
Full managed iteration orchestration remains unavailable. Managed implementation,
commit preparation and explicit initial draft publication have separate verified
controller boundaries.

Task continuation first validates deterministic identity, legal state, authorization
and retained allowances, including a matching native claim when recovering. These
checks precede repository-decision discovery or semantic matching. Valid native
preparation then runs before consumed evidence is captured, so prerequisite changes
are included in the first assignment rather than invalidating its own checkpoint.
Configured local retry ceilings resolve through effective scope precedence and
remain bounded by each task's retained ceiling after restart.


Each managed lifecycle admission now retains a compact hash of its prior native
entry and its original retry/recovery authorization. After the native store
reserves a claim, the lifecycle commits that claim ID before model execution.
Together these references distinguish a verifiable pre-admission gap from
missing evidence after a possible launch. Pre-admission continuation retains the
already authorized attempt; terminal original/native evidence is reconciled by
its exact claim without reserving another retry or cycle. Missing/damaged
post-admission evidence remains blocked. Failed terminal outcomes are retained
before a separately authorized retry. These markers avoid repeating completed
native work or reconstructing an uncertain launch and do not replace native
claims, original results or budget ownership.

Deterministic controllers in a managed PR plan keep controller checkpoint and
journal semantics; they do not receive a native task key merely because the
plan has a managed worker. Preflight and execution share the same task graph
transformation for alternatives and simplification. Dependency/group validation
therefore precedes scheduled boundary work. Non-PR continuation uses an explicit
resource policy including readable __pycache__ and .pytest_cache directories.
The original resource/hash policy stays unchanged for compatible task captures.
Runtime outcome failure is authoritative for dependency admission: a required
predecessor with an execution/validation error or blocked/interrupted state cannot
release descendants even if its immutable semantic original says complete.
Optional predecessor handling retains its explicit configured behavior, and
unrelated eligible tasks continue.

Non-PR SDK continuation fingerprints the selected effective options, behavior
role/guidance digest, prepared inputs and executable along with its readable
source and external execution contract. These are transient projections hashed
for freshness, not retained settings snapshots; unrelated policy stays outside
the projection. The controller checks the projection again before acceptance.
The external runtime contract cannot substitute for Go-owned consumed settings.

Completed non-PR SDK checkpoints retain compact native-evidence references in
their existing outcome artifacts: assignment, native task/file, receipt hash and
original-output hash. The existing native-results envelopes preserve immutable
SDK receipts and original text; no second original or conversation is copied.
Reuse validates those actual bytes and terminal SDK evidence before preparation;
terminal envelope recovery validates the same references. This avoids repeating
paid semantic work without inferring native evidence from normalized JSON. Missing
or damaged originals block continuation while preserving current allowances and
other completed evidence. Deterministic controllers remain governed by their own
checkpoint/journal evidence, and managed native validation remains unchanged.

A new accepted run explicitly creates its queued control. Every later mutator
requires the retained control to exist and validate; loss cannot synthesize empty
tasks or allowances. Owning cancellation signals active work even if persisting
the stop fails, reports that failure, and leaves missing/damaged history intact
for reconciliation. Initial creation refuses any existing retained run/artifacts.

The deterministic `dk-ci` handler is a read-only live gate, distinct from
checkpointed mutation controllers. Continuation re-enters its existing observation
window and reads current exact-head GitHub checks; previous gate outcomes remain
immutable attempt references and do not authorize dependent admission. Terminal
transport recovery and explicit continuation after success also pass through this
gate. Current success is required, and missing/unavailable, pending, failed,
canceled, skipped or neutral checks cannot stand in for required successful
checks without supported policy proof. Other completed work and consumed native
allowances stay retained; CI observation does not restart CI or reset deadlines.
Previously successful check identities must remain present and passing; the
controller validates their original outcome references across failed observations
so a disappeared check cannot be hidden by unrelated passing checks.
Check runs retain the app ID, workflow when available and name across reruns.
Commit statuses use their context. Version 2 round keys recover older producer
identities from the last retained poll. An absent original leaves the upgrade
blocked and preserves the observation window and ownership.

Only controller-owned CI dependency evidence omits elapsed/remaining polling
counters. The immutable observation output retains them; head, check identity,
run/attempt, conclusion, policy and other evidence remain in the dependency
identity. Native reports with identically named fields remain substantive.
Read-only CI has dedicated interruption admission that requires its retained
live-check identity and a running workflow, preserves observation history and
never authorizes mutation controllers or uncertain native attempts.

Every lifecycle transaction validates persisted task and attempt shapes before
writing. Attempts must remain arrays of known attempt states and valid result
references; unknown or damaged history is not coerced. Local retry counts and
ceilings must be nonnegative integral values, and current configuration cannot
raise a valid retained lower ceiling. Managed/controller rows legitimately omit
local ceilings because their native stores/journals own those budgets.


Stage freshness uses the existing capture, outcome and task references. Accepted
root request identity continues to pin instructions, selectors and permissions;
leaf assignment identity is separate from changing predecessor/live evidence.
Only the selected stage binding and consumed dependency results reach a leaf.
Explicit empty path/input selections remain distinct from omitted selectors.
Mandatory dependency evidence includes boundary review_context with body reports.
A genuinely missing selected source root is captured as missing; a traversal error
inside an existing root blocks acceptance and reuse. Managed Git-resource capture,
selected-path admission, non-PR capture and decision-path expansion share the same
root-entry test. An existing tracked or unlisted symlink with an unavailable target
is not an absent selection, and a failed descendant traversal cannot collapse a
readable subtree into a missing marker. Existing file-resource fields and unscoped
resource fingerprints are unchanged. Scoped captures traverse logical broker paths
and retain their checkout-relative physical destinations, including paths beneath
directory aliases. File bytes, executable modes, directory membership and alias
repointing therefore govern admission, acceptance and reuse. Physical destinations
must remain within the checkout and outside Git administrative paths. Managed
captures require every selected physical file to be independently enumerated as a
regular Git source; an ignored selected target blocks admission before byte capture.
Unrelated ignored entries retain the global no-reuse guard. The prepared managed
broker admits exactly the captured logical file names; later file creation requires
refresh before it can be read. Listings return these same logical names for reads.
Non-PR capture and knowledge-path expansion share the logical traversal and bounded
node/depth policy. Compact path routes avoid repeated semantic work against
unobserved alias targets without copying source bytes into workflow state.
Selected effective policy,
behavior, model/runtime contract and original/native validation stay mandatory.
Repository-decision queries honor explicit empty scopes instead of expanding them
to all changed files. Semantic workers cannot independently expand their selected
knowledge through ambient catalog search/get tools.

PR pins and explicitly consumed feedback are read before assignment capture and
again before acceptance; inconsistent feedback/pin snapshots require refresh.
Controller and managed captures are compared before native admission; an observed
mismatch prevents launch even if a task claim has already been reserved. These
filesystem observations do not atomically cover claim-store lock waits or native
launch. A later edit can still permit execution; the acceptance capture rejects
changed evidence and retains the stale output and original claim. Changed completed work returns
needs-refresh and pauses selected dependents; unrelated siblings keep valid
originals. Explicit retry can authorize the bounded semantic reassessment below.
Fresh-session continuation of a successful semantic run rechecks these captures;
live CI and feedback reobserve current evidence. Neither semantic reuse nor a
historical boundary review grants publication/readiness coverage. Publication
controllers remain unavailable where complete prerequisite gates are unported.

An input change during managed execution adds one immutable stale-output artifact
and its hash reference to the existing active claim/attempt. It preserves returned
bytes and terminal receipt separately from successful-result eligibility, keeps
claims and budgets intact, and is validated before explicit recovery. This small
reference avoids reconstructing an already executed semantic attempt after a
fresh-session restart; expected avoided semantic work justifies the storage and
hashing cost. No measured API dollar savings are claimed. Missing or damaged
original/native/stale evidence blocks admission instead of resetting history.


Hoisted reviewer stages retain their original direct-slot binding, including an
explicit empty scope and prefix-adjusted task numbering. Reviewer deduplication
and first-declared boundary identities include a nonempty binding record;
unbound assignments keep their legacy identity. Directory bindings expand through
the bounded resource traversal into actual file paths before decision matching,
so file, directory and glob commitments governing descendants remain selected.
Initial managed decision enrichment is delivered to the worker before its claim;
subsequent capture compares that exact prepared handoff. Terminal recovery validates
original/native references before queueing freshness reentry, which can reuse the
paid semantic outcome while rechecking its current consumed evidence.

PR lifecycle observations read PR metadata and target ref, then head ref, then PR
metadata and target ref again. The head-ref read lies between PR reads; the
final target read follows the second PR read. These finite observations run at
semantic admission/acceptance, each CI snapshot and publication dispatch/readiness,
but changes between requests or after the final read can remain undetected. Closure
and merge stop PR work; inaccessible refs preserve deletion/access uncertainty.
Source-local bindings still omit unrelated head/base freshness, but cannot omit
mandatory lifecycle availability. The observation pin is transient: existing
captures, stale-output artifacts and claim/budget records retain semantic evidence.
Only prepared publication expectations add compact base/ref/state pins to their
existing journal record. They avoid repeating semantic preparation against stale
publication inputs; they grant neither permission nor fresh readiness.

The repository write broker checks editing lifecycle and live write access around
each local effect. A post-write race preserves its result for reconciliation.
Managed readiness and edit controllers also use these lifecycle gates.
GitHub comment, edit and review endpoints lack atomic head/base guards. Review
commit IDs remain explicit. Post-send drift returns a
residual-race disposition and only read reconciliation may follow. Effect receipts
can survive closure while readiness stays blocked. Pre/post reads cannot exclude
changes after the final observation. Automatic push integration, reopening,
branch/PR creation and managed readiness remain separate authorized controllers.


Managed semantic completion now has a separate acceptance boundary. The generated
schema-1 contract requires scope, evidence, validation and deliverables. It is
excluded from compatible primary fingerprints; its digest is separately consumed
by lifecycle admission. The contract, original primary hash/claim/fingerprint,
bounded round IDs and immutable response references live in `go_completion` on the
existing contract-v2 entry. Initial complete checklist evidence is validated against
the original native output. Missing or unfinished items retain successful primary
analysis but block task success and dependent admission. Native receipts remain
separately validated; checklist prose cannot establish external readiness.

Primary SDK observations bind original text, invocation/task/cost identities,
completed terminal status and provider/agent consistency to the SDK-owned immutable
native-results authority and captured task assignment. Managed SDK workers record
that authority independently of optional result callbacks. The store applies the
same validator at initial recording, original reuse, replacement admission and
terminal reconciliation. SDK-marked records, SDK-shaped maps and known Go SDK
contracts cannot fall back to opaque native-host observations. Older SDK records
without the compact reference must match their entire immutable receipt against
existing assignment authority without rewriting history; missing authority blocks
recovery. Explicit generic historical native-host contracts retain their declared
binding, inventory, pass and driver requirements.

Completion-only continuation reads the existing content-addressed assignment and
supplies its original instructions, selected inputs/options and role alongside the
primary report/reference to a bounded native check. It reconstructs the captured
logical file allowlist before installing tools, including on fresh-session recovery;
historical checks retain their original input values and admitted names. It never
reserves a primary attempt, retry or review cycle. Each check is admitted durably
before submission. Unknown terminal effects leave a running/interrupted/uncertain
round blocked; explicit retry/recovery
flags cannot replay it. Successful check artifacts retain original bytes and a
compact reference to the existing native-results receipt. Its assignment binds
the task key and exact round; reuse verifies the SDK task/cost identities,
supported artifact schema, round and
normalized/original equality. Proven terminal parser or native failures use a
supported failed-artifact schema that retains raw original bytes and terminal
receipt provenance without inventing normalized success. They consume the same
submission allowance and permit only its remaining checks. Missing, foreign or
damaged terminal authority leaves interruption/uncertainty blocked. Successful
acceptance still requires completed native execution and the full report/checklist
contract. Changed contracts cannot reopen unresolved rounds.
Completion acceptance and later workflow-outcome persistence are separately
reconciled by original primary claim, closing the terminal-write gap without new
model work. Exhaustion blocks required work. An existence marker prevents
a lost native manifest from renewing consumed allowances or hiding an uncertain
claim. Fresh subject initialization persists the empty manifest before a managed
definition can retain input snapshots, including custom investigator definitions
and standalone LeafDefinition capture. Read-only inspection does not initialize
state. Any non-lock retained content, including legacy snapshot-only first attempts,
blocks recreation of a missing manifest; malformed or unreadable state also fails
closed.

The saved primary capture defines applicability. Without explicit retry, relevant
semantic changes block the affected work and its descendants while unchanged
siblings remain reusable. Explicit retry admits a fresh primary only for changed
selected sources or consumed semantic inputs under the same accepted assignment,
permissions, options, behavior and runtime controls. A durable controller refresh
identity lets affected managed tasks share one retained review-cycle charge across
sessions; another movement of an already assigned task requires another cycle.
SDK leaves instead consume their retained local retry allowance. Reservation and
authorization precede native admission, so a crash before a native claim cannot
mint another cycle or retry. A newly affected task still requires explicit retry;
resuming an already admitted task uses its saved authorization. Unknown primary
effects and interrupted/uncertain completion rounds block refresh. Unsubmitted
obsolete checks may be retired. Immutable capture and acceptance references retain
prior originals, check artifacts and spending history without copying conversations.
Submitted checks against old primaries remain charged to the task allowance after
successful, failed or interrupted replacement; their findings cannot certify the
new semantic inputs.
Scheduled historical completion checks validate the retained run/phase assignment
and original result, without claiming current-source coverage. A task-store
checklist-contract refresh uses only remaining checks against the same primary;
it does not replace analysis. Accepted reports project findings from the primary
and all contributing check artifacts for that primary, including earlier failed
rounds and retained contract-refresh checks. Their compact source references are
validated on reuse; primary original bytes remain unchanged. Completion and
dependent/finalizer validators use this derived report. Full legacy checklist
formats and reassessment beyond bounded task continuation remain unavailable.
Non-PR SDK leaves admitted through Engine require an initial checklist and retain
their lifecycle/native-receipt retry rules. Repository-decision investigators and
custom managed definitions keep their own captured contracts; definitions without
`go_checklist` do not implicitly require this generated checklist.

These compact references avoid paying for repeated primary analysis or reconstructing
uncertain accepted work in a fresh session. The expected avoided native analysis
cost exceeds creating and validating small checklist artifacts; fixture execution
counts are proxies, with no measured API-dollar savings claimed.
Managed implementation effects, integration, initial draft publication and
readiness each have their own controller boundary.

Managed workspace admission is an explicit immutable plugin request option.
The manager prepares a private intent under the existing XDG task-state root
before any Git mutation, then derives the runtime-only checkout from the run ID
and accepted request digest. The accepted directory and request never change.
The CLI validates this binding and actual runtime directory before attaching the
same capability to captures, the engine and runtime boundary gates. Descriptor
validation precedes configuration context resolution: repository/upstream identity
comes from the accepted source checkout, while explicit overrides and PR identity
contradictions retain their existing rules. No-origin path scopes therefore keep
their saved policy across runtime substitution and restart. Semantic and
deterministic task admission/acceptance, including retained outcome reuse, check
ownership. CI and future staging/publication gates share the same controller
check; no mutation capability is granted by these gates.

All managed workspace entry points and native Git calls reject ambient
repository/index/object/config routing overrides before inspection, intent or
mutation. Revision resolution shares the same guard. This preserves physical
checkout/index authority without changing process environment or legacy capture
contracts; rejected recovery retains its ledger and foreign source index bytes.

Native Git creates a zero-lease branch with an exact ownership reflog marker,
then registers the worktree. Intent, branch and ready checkpoints reconcile the
creation gaps without duplicate branches or ownership. Physical common-directory
and worktree identities, exact branch history/marker and registration/path checks
reject replacements and collisions. Clean deletion recovery retains its original
snapshot and branch under a durable recreation intent. It removes only its absent
registration without force, never globally prunes worktrees, and accepts a
recreated directory only after the original expected state matches. Missing owned
bytes or known foreign/uncertain observations require reconciliation instead.
External commits keep their original history and authorship and block admission;
automatic incorporation belongs to its separate controller.

The compact private ledger stores source/assignment identity, per-file expected
hashes/modes/index entries, per-path effective cached-diff semantics, and
content-addressed ownership receipt references. The cached diff distinguishes
intent-to-add flags that mode/object/stage/tag listings omit. Owner execute bit
0100 supplies Git's executable-mode evidence. Ledger schema 2 requires the staged
map, including an explicit empty map for a clean index; older schemas and missing
or unsupported semantic evidence block recovery without replacing owned history.
Receipts bind the exact admitted before state, intended after state, authorized
paths and preceding receipt; reads validate the chain and owned-path union.
Tracked deletion, staged/unstaged divergence, renames, modes, symlinks, untracked
and ignored files all participate in freshness. Foreign observations retain
compact immutable hashes/path evidence and block clean recreation after deletion.
These references avoid reconstructing workspace ownership or repeating semantic
work after restart; they copy neither source bytes nor conversations and do not
replace native originals or task budget stores. Offline fixtures establish
recovery and execution counts, without measured provider-dollar savings.

Workspace observations run twice and compare around controller operations, but
external writers do not share the private ledger lock. These finite reads cannot
prove absence of a write after the last observation, and native worktree removal
is not an atomic comparison with outside writers. No-force Git removal preserves
observed dirty content; failures retain intent for reconciliation. Edit,
staging and publication controllers must validate their exact intended effects
and repeat the gates immediately before and after mutation. Managed writes
use the durable effect controller with the original workspace authority.

Validation profile admission is a Go-only extension to the pinned configuration
schemas. Broad location resolves once at request acceptance through defaults,
user, upstream, repository and invocation; absence selects CI. Structured
`no_local_broad` restrictions retain their source and accumulate across scopes.
The plugin's existing private run envelope keeps a versioned selected profile,
winning provenance, consumed-policy source/hash references and the digest of the
already retained original request. It copies no conversation or settings snapshot.
Resume forwards that immutable selection through the CLI, workflow children and
native assignment; it neither reselects policy nor renews task allowances.
Missing, corrupt or unsupported evidence cannot create an empty permissive profile.
This compact record avoids repeating policy interpretation and prevents a resumed
assignment from silently changing execution authority. Its expected avoided
analysis/recovery cost exceeds reading and checking the small reference list.
No provider-dollar savings measurement is claimed.

The Runtime repository broker exposes policy/routing through the same restricted
SDK tool boundary. Implementation, repair and targeted tests route locally; broad
validation routes to the selected location. A Go integration may register a
versioned operation with a trusted kind, exact selected-test identities, source
paths and callback. Models may submit only its operation ID, never command bytes,
classification, selection, callback or permission. Targeted tests and necessary
compilation are one operation and need no approval in either profile. CI profiles
and accumulated user restrictions reject broad local build/suite/formatter/linter
operations before execution. The production CLI registers AST-verified exact Go
test recipes with necessary compilation, plus manifest-selected closed project
adapters, on ordinary implementation tools and the deterministic `dk-validation`
controller. Routing metadata grants neither a CI scheduler nor full develop/edit/draft/ready control.

Delivered capabilities freeze their accepted profile and recipe. Each execution
checks the current consumed policy projection, the current registered recipe
revision/selection and its selected source bytes/routes. Broad policy changes
revoke broad execution permission without changing the accepted request; targeted
access is independent of valid broad-only changes. Malformed policy blocks
admission. Each originally accepted operation has independent admission and
refresh diagnostics. Unrelated settings, uncompiled dependency tests and unrelated
custom recipe changes/removals/invalid entries leave unchanged operations admitted.
Changed original custom recipe authority cannot be renewed through refresh. Recipe revisions are controller contracts for callback code and external
inputs. Go function code pointers cannot establish function-value identity:
closures and
method values can share code. The broker relies on the explicit controller recipe
revision contract for callback code, captured state and external inputs; it does
not claim to detect same-revision callback replacement.
Workspace ownership and prepared PR lifecycle gates still precede tool execution.
Recipe effects are required and default to denial when absent or unsupported.
Source-write callbacks require explicit write authorization and implementation
role, refuse managed workspace edits pending effect receipts, and check current
editing/PR permissions before and after callback execution, including failures.
A failed callback has uncertain effects; its error and any actual returned receipt
survive reconciliation, while an absent receipt is omitted. No successful effect
is inferred from an error or a nil map. Applied source bytes remain for inspection. Read-only validation never
grants source-write authority.

Retained selected-test reuse binds the original caller-asserted `reuse_contract`
from the immutable accepted execution identity. Captured project resources do not
pin the toolchain, standard library or arbitrary external test inputs. An empty
contract, failed checkout inspection, ignored entries or incomplete bounded
traversal disables authoritative warm reuse while retaining historical outcomes
and allowances; a completed test is not replayed to replace missing evidence.
Fresh targeted execution does not require a reuse assertion.

The sole project process constructor is `projectProcessCommand`: a private closed
recipe switch selects literal `go`, `gofmt` or `cargo` and controller-owned argv.
There is no executable/argument configuration, shell, helper or native-worker
fallback. Read-only
`list -e -json -deps -test` inspects exactly the accepted package under the same
sanitized environment as `test -json` with one exact accepted function name.
Native package metadata establishes active test membership, including platform
filenames and build constraints; AST inspection then requires one unique selected
file/function across active internal and external test packages. Metadata errors,
incomplete/partial/truncated records and ambiguous or excluded selections fail
before a test body runs. Streaming selected-event observation rejects repeated
runs or terminal events and preserves skip/fail rather than allowing a later pass.

Admitted active project compilation resources are bounded regular files physically
inside the module without symlink traversal. The scope includes Go sources,
assembly, headers, system objects, transitive local assembly includes, local
imported packages, module files and native-resolved embedded files. Only the
explicitly selected package contributes test inputs; imported dependency test files,
embedded test resources and test-only imports are not compiled or captured.
Inactive files are not claimed as compiled inputs. The active `.s` symlink escape regression is rejected before dispatch;
local `.s`/`.h`/`.syso` packages execute natively. Metadata and resource scopes are
rechecked before dispatch, retained reuse and acceptance; resource changes retain
original outcomes and consumed allowances. Standard-library resources and known
Go-generated/toolchain assembly headers remain trusted toolchain inputs, not a
claim of full environment receipts. Ordinary cached third-party dependencies
use native module identity/version and the fixed canonical module-cache root to
verify extracted directory and cached declaration locations. Legacy archives may lack an extracted `go.mod`;
the canonical cached declaration remains required, and explicit extracted-file
absence is captured so its creation revokes old admission. Their active
compiler resources and module declarations are bounded physical regular files
with no symlink traversal; compact hashes stay controller-private and never
expand worker source scope. External mutations revoke dispatch and retained
reuse; source hashes still require the original external-input reuse assertion.
The same snapshotted sanitized environment, including module-cache location,
serves metadata and execution. Module identity is parsed by Go, including valid
trailing comments and quoted paths. Bounded directive tokenization rejects root-module replacements, including unused `replace(` blocks, independently of whitespace; comments and quoted identities remain valid. Nested modules and opaque includes fail explicitly.

A local toolchain, disabled workspace/user config/ambient Go flags, offline module
lookup and compilation with cgo disabled bound the supported environment. Metadata has a
30-second context and 4 MB output bound; tests retain a two-minute context,
90-second test timeout, bounded pipe wait and 64 KB output. Production SDK
`ToolsContext`, Runtime `RepositoryToolsContext` and deterministic CLI calls pass
the active workflow context through initial metadata preparation. Cancellation
propagates as cancellation and prevents later per-selection launches instead of
becoming an availability diagnostic. Context-free compatibility helpers remain
for trusted callers; production metadata does not use them. Project code executes
with the invoking user's OS access; this is not OS isolation of tests/build scripts.
The process-policy AST fixture permits literal project tools only in the closed
constructor and only process-group lifecycle signals in its supervisor, without
a generic command or model argument escape.

Validation unavailability does not withhold independent source read/write
capabilities. An explicit `refresh_validation` re-inspects and captures only the
same immutable profile, exact accepted selections, original per-operation recipe
authority and source scope after authorized repair. Delivered stale evidence cannot execute
before refresh. Refresh changes no task/request identity, permissions, native
claims, retries or consumed allowances; it is not authorization for another test
or scope. Malformed retained authority still fails closed.

Configured task children and finalizers can invoke deterministic validation with
engine-generated predecessor, boundary-review and task-report evidence. The engine
binds each generated field (`previous`, `run_start`, `tasks`, `review_context` and
selected `repository_decisions`) to private in-process provenance at its trusted
production site. Digests cover the normalized bytes actually delivered to the
child; endorsing one field never endorses other inherited inputs. The controller
verifies each field independently of the operation-only model schema and rejects
forged or changed fields. Reconstructed plans rederive provenance from retained
children on resume without new durable authority, permissions or allowances.
Stage source/input bindings remain in force. Offline simulated semantic reviewers
exercise successful start/both boundaries before required native validation and
required validation finalizers; this does not claim live provider review evidence.

The same recipe/tool setup serves the deterministic plugin→CLI controller and
ordinary implementation SDK tools, with independent repair and same-authority
refresh. Plugin records keep exact selected tests and
winning provenance beside existing compact profile references. Its retained
controller checkpoint captures consumed sources/recipe/selection, rechecks before
reuse and acceptance, and preserves historical originals on changes or uncertain
launches. It does not replay interrupted test processes or claim current CI or
readiness from a historical validation result. Offline native
fixtures prove exact selected pass/failure, compile failure, excluded tests and
local repair in both profiles without provider calls. The managed development
loop uses these receipts alongside its own local or CI round evidence.

Project adapters are typed Go code, not repository-supplied command declarations.
`go.mod` enables fixed `go-build`, `go-suite`, `go-format` and `go-lint` recipes;
the build compiles and links with its output directed to the platform null device,
preserving checkout files; the formatter reports unformatted captured Go files
without writing them.
`Cargo.toml` enables fixed offline/locked/all-targets `cargo-build` and
`cargo-suite`. Cargo configuration/alias/tool overrides are unsupported, including
new overrides after capability delivery; automatic toolchain installation is
disabled and build artifacts stay in a private task-state cache. Missing native
tools cannot fall back to an interpreter. Native executable files must be bounded
ELF/Mach-O files; their resolved path and bytes are pinned before dispatch and
checked afterward. Header classification and streaming SHA-256 use the same
no-follow bounded descriptor with replacement/modification checks. A single
refresh batches admitted recipe discovery and tool identities; a deterministic
controller prepares only its selected operation, while SDK delivery retains the
complete original catalog. The intent reuses the same-call fresh source/tool
observation; native launch and
post-execution freshness still read current bytes without a cross-request cache.
Models choose only an admitted operation ID. Additional
ecosystems and exact Cargo selection require another verified adapter. Broad
adapters require a regular source tree without symlinks; exact Go selections
retain their narrower active-compilation resource rules.
All four broad kinds use the same original/effective profile and source/role/
setup/development/lifecycle guards as exact tests. CI denial happens before any
validation process; local broad requests use the same production dispatch as
targeted tests, without model/helper execution. Assignment asset settings cannot
override native executable restrictions.

Before a project launch the existing task manifest retains a schema-1
`go_project_executions` row keyed by assignment/operation, with its original
input/authority intent and bounded attempts. PR and repository subject identities
remain unchanged; originless checkout receipts use a deterministic private local
subject. Native entries, originals, claims, run/cycle/retry limits and completion
records remain under their existing owners. Each terminal execution has one
immutable artifact in the same results directory and a compact hash/reference
on its attempt. Encoded intent admission is bounded at 1 MiB including outer
identities, receipt JSON at 3 MiB, and the immutable envelope at 5 MiB across writing,
validation, reopening and reconciliation. These limits account for sixfold JSON
escaping of the 64 KiB raw argv, duplicated selected-test identities and two
64 KiB presentation streams, plus two base64 retained prefixes (at most 88 KiB
each). Identity and retained bytes are never shortened to fit serialization. Oversize evidence is
rejected before durable writes, preserving an existing uncertain intent.
No settings snapshot, conversation, duplicate outcome store or
native authority is added. Intent/receipt fields identify command/argv, selected
tests and compilation, exact native executable, sanitized-environment digest,
observed checkout-tree digest and consumed-resource digest. Tree observation
hashes ignored/untracked regular files, names, modes and link destinations without
following links, excluding Git administration, with 100,000 nodes/256 levels,
8 MiB per file and 128 MiB total. New tree observation does not change compatible
semantic source captures. Relevant sources/tool/environment participate in
existing validation capture, reuse and acceptance; unrelated source changes do
not revoke a selected compilation. The original external-input reuse assertion
remains necessary for toolchain resources and arbitrary test inputs.

Execution runs in a new process group. Workflow cancellation/deadlines kill that
group, command wait and pipe copiers are joined with bounded draining, and final
group cleanup runs after parent exit too. Metadata keeps its 30-second/4 MiB
limits; validation keeps its two-minute limit and Go tests their 90-second timeout.
Stdout/stderr each retain at most 64 KiB, separately reporting complete-stream
byte totals/hashes and raw-prefix truncation. Each stream also carries its exact
retained prefix as base64, with retained-byte count/hash, before SDK delivery and
JSON persistence. The text view is valid UTF-8 and at most 64 KiB, with explicit
replacement and presentation-truncation flags. Split multibyte characters and
invalid bytes remain exact in the authoritative prefix. Historical text-only
receipts stay immutable; the runner cannot reconstruct previously lost bytes.
Controller identities (source names/links, argv, native path, directory and
sanitized environment) use the supported UTF-8 contract and are rejected before
hashing/dispatch when invalid, without narrowing valid Unicode/control names.
Bounded writers expose no promoted copy method
that bypasses the cap. Full selected-event parsing continues beyond retained
output. Truncation is not proof of success or an automatic failure: independent
run/pass events and successful joined execution remain required. Cancellation,
deadlines, failed draining and missing/skip/fail evidence cannot establish success.
Terminal accounting has a separate bounded cancellation-independent context.
Post-execution source/tool/setup/authority/PR movement retains actual output,
terminal receipts and applied project effects while refusing acceptance. Finite
pre/post observations cannot exclude an outside write after the final read.

An uncertain/pending project intent blocks replay under the same assignment and
operation, including after changed source or native recovery. Receipt inspection
through `validation_receipt` can reconcile an already-written immutable terminal
artifact after a lost manifest commit; absent terminal evidence stays uncertain,
never inferred from process disappearance. History/version/identity/hash failures
remain blocked and byte-preserved. Terminal records are execution-only historical
evidence; a native model report cannot replace them or grant fresh CI/readiness.
The 64-execution cap bounds each assignment/operation history without resetting
existing native allowances. These compact references avoid reconstruction or
duplicate validation after interruption; no measured API-dollar savings are
claimed. Offline fixtures exercise actual controller/SDK/plugin delivery, native
selected tests, all broad gates, native Cargo and compiled tool fixtures, separate
stream bounds, inherited-pipe cleanup and immutable recovery, without provider
quota or external mutations.

Scoped human-decision admission is an additive Go policy contract, separate from
configuration precedence. `start_workflow.decision_policies` and direct `run`
requests accept typed gates and sourced semantic proposals. Each binding keeps an
exact source quotation, authority, typed applicability and a digest of its
consumed original request, normalized preference record or confirmed repository
decision/proofs. The existing accepted request envelope owns original user text;
child assignments carry its digest reference. Semantic interpretation is evidence,
never an approval or an exception to an explicit user gate. Source-backed
preference paths, exclusions, modes and conditions cannot be narrowed by an
interpretation. Decision exceptions reference existing verified commitments;
proof loss, stale/unknown status and missing authority cannot establish permission.
Decision sources and exception references resolve effective RepoDecisions
authority using the explicit repository/upstream context. Its author/kind policy
is included in the governing projection; changes invalidate relevant reuse and
write checks without replacing admitted evidence or affecting unrelated scopes.

The existing workflow control transaction retains the admitted profile and one
question per unresolved policy, source scope and consumed evidence. Clarification
answers contain only the explicit user excerpt and exact question/governing
binding plus an exact-excerpt digest. The original run envelope pins the admitted
profile digest so shape-valid projection loss cannot remove a gate. Same-scope answers are reused across restart and equivalent sibling
work; silence, mismatched scope/evidence or changed sources do not answer a
question. Clarification resolves interpretation only; the gate stays binding.
The validated transaction selects a compact source-bound interpretation for the
prepared assignment. A private controller handoff delivers that selection to
the SDK prompt and native consumed snapshot without adding it to its own
applicability hash or changing the original request identity. The SDK rejects
serialized/direct-call forgeries or a changed prepared assignment. Siblings
receive only their applicable selection, never the complete answer history.
Structured suggestion publications retain the same withholding boundary through
their existing current authorization callback, using actual reviewed changes or
the current source path. Journal reentry rechecks relevant source authority;
inspection and unrelated authorized effects remain independent. The shared
controller predicate keeps standalone unstructured feedback on prepared native
admission; managed fixing uses the per-item controller described below.
Selected source bytes/routes, effective semantic instructions/options/role/behavior,
selected repository decisions and substantive predecessor reports bind the
clarification. All selected named inputs are bound after preparation, including
production-refreshed feedback and selected head/base/target pins. Early policy
admission checks authority, current governing sources and whole-workflow stops
without retaining provisional ambiguity questions; prepared clarification must
pass before native admission. Unselected facts do not change applicability. Only
incidental controller-envelope IDs/status transport are excluded. Equivalent semantic assignments can share an answer; changed governing
semantics require a scoped clarification before native admission. Source observations use the
existing bounded traversal and readable-cache contract. New scoped questions
consume no native attempt or retry. Existing native originals, completed sibling
results, claims and consumed allowances remain under their original ownership.
An explicit original-request whole-workflow stop prevails over every scope.
Policy status reads use the MCP caller context, with a 20-second status/list cap;
positive waits include lock contention in their requested duration. Zero waits
and the compatible context-free Status entry point use a validated nonblocking
control read. Unavailable evidence returns an explicit error. Blocking and
nonblocking reads share control/profile validation and never omit a policy.
Cancellation reaches status workers before the server waits for their exit.
Normal positive wait expiry preserves its last fully validated nonterminal
observation even if status entry races the internal deadline. A typed policy
projection failure still fails explicitly, and caller cancellation always wins;
no missing or unobserved evidence is synthesized at the wait boundary.
Preference source admission rejects added task/kind/exception narrowing. Old
retained profiles remain readable with unchanged bytes/proofs; matching ignores
unsupported caller-added kind/exception restrictions for preference sources in
both admitted and current scope. Source paths, exclusions, modes, conditions and
provenance continue to govern, while unrelated scopes remain independent.

Trusted runtime root/origin references preserve original task scopes through
ownership routing, nesting, reviewer hoisting and shared reviewer assignments.
Relative direct slots match their original subtree, never another nested slot
with the same number. Synthetic finalizers extend each trusted origin with
`/finalizers`, so a body slot cannot select its sibling finalizer slot or nested
finalizer reviewers. Deduplicated reviewers consume every original-stage scope
without changing native/task IDs or once-per-run identities. Role inference for
policy matching precedes standalone semantic admission, while serialized retained
admission identities keep their original role representation. Policy and retained
aggregate admission use one composite classification.

At leaf admission/reuse and semantic acceptance, missing or changed relevant
sources pause affected work and its normal dependents. Unrelated eligible tasks
can continue. Completed reuse checks governing policy again after preparation
and the final consumed-evidence capture, before returning success or releasing
dependents. Fresh semantic acceptance checks policy after callbacks/captures too;
these finite observations do not claim atomicity with outside source changes. Known changed preference applicability is checked as the union of
admitted and current scopes, so replacement or deletion cannot remove an admitted
constraint. Profiles are immutable on continuation and cannot be replaced by
settings precedence. Invalid/lost retained profiles fail closed; they are never
recreated as an empty set. Private status exposes retained questions and the
minimal `answer_workflow` transport records an explicit clarification without
resuming or changing accepted options, permissions or original instructions.

The shared action gate extends the existing PolicyControl record with typed
boundary/effect scopes, explicit sourced permits and compact independent native
assessment references. Exact paths and change kinds remain deterministic, with
both rename endpoints, deletion, content hashes and modes. Policy questions for
unchanged effects reuse their original answers. Changed proposed bytes, source
routes, selected inputs, effective assignment or governing authority require
reassessment and a fresh applicable permission; successful tests, editing-worker
labels and silence never grant it. Original development controls and later PR
controls are checked separately. Consumed repository-decision and typed-knowledge
selections are refreshed before effects; unrelated selections preserve reuse.
Dismissal permission includes the actual dismissal classification.

Runtime source tools check immediately before effect while holding the physical
root and parent edit locks. New parent creation is part of that checked effect;
newly resolved paths must retain their approved identity. Standalone tools without
the private control handoff conservatively deny matching effects. Codex remains
read-only with native executable tools disabled and approvals denied; Claude
exposes only the broker catalog. Native patch/alternate tools do not receive a
write capability. These restrictions do not sandbox trusted project tests, build
scripts or registered Go callbacks. Necessary compilation and selected tests keep
their existing admission independently of human source-edit gates.

Semantic applicability is a separate bounded read-only engine task, scheduled by
Go before editing. Its own input contract preserves source selection and delivers
actual proposed bytes, governing commitments, and only the selected original
inputs, including explicitly empty input selections. It retains its original
task/allowance identity and immutable SDK receipt, and is
absent from editing workers' tool catalogs. Consumption checks exact task, source,
policy, action scope, role and native receipt; an unknown, damaged or stale
assessment blocks. Applicable semantics still require explicit human permission.
Candidates over the 32 KiB proposal or delivered-context limits require subdivision.
Assessment references avoid repeating paid semantic work without copying native
results or introducing another store; no measured API savings are claimed.

Registered source-writing validation callbacks carry a frozen exact change plan.
Unknown output scope stays restrictive after a generic permit or semantic
assessment; explicit empty plans and pathless publication remain distinct.
Logical and physical endpoints remain
associated with their own exact change at human gates, while physical changes
and route evidence substantiate source-effect proof. Pre/post tree proofs detect
expanded or partial effects and preserve foreign source bytes and index contents. The existing
task project-execution journal retains intent before callback entry and terminal
receipt after source-root/nested permission (including special mode bits), index,
validation-profile, setup, Runtime workspace and PR lifecycle/permission
observations, even on cancellation or changed authority. Later outer Runtime
checks remain necessary for finite observation races. Full directory mode
observation is specific to effect proof. Ordinary project trees retain the legacy
kind-only directory representation; historical receipts are never rewritten.
Pending or uncertain effects prohibit replay. No rollback over foreign work is
attempted.

Controller-derived policy selector resource pins live in the existing policy
control. Current file/directory/glob projections include equivalent physical
selectors and exclusions, without granting source capabilities or detaching
rename/change-kind associations. Permits and independent semantic evidence bind
that scoped projection. Relevant movement of accepted or current routes blocks
before effect, including after fresh delivery; unrelated eligible work remains
available. Metadata traversal retains existing node/depth bounds and resource
evidence fits the existing 16 KiB governing-evidence bound. Missing, damaged or
newer resource records cannot replace original questions, answers or native
history. A versioned expected-digest reference beside the observations anchors
established entries in the same policy control; omitted established payloads
cannot initialize from changed routes. Legacy pre-pin admission can initialize,
and complete legacy payloads retain their own identity during anchoring.
These observations do not provide an atomic filesystem snapshot.

Suggestion commit/push and finding-dismissal authorization consume the same gate
using the reviewed payload and current source; fork-CI publication retains its
unknown-scope restriction. Existing journals still own sends and reconciliation.
Managed edit, stage, commit, push and readiness controllers also consume the
Runtime action boundary with current observed effects. Private reporting and
explicit answer and continuation use the same questions and controller
boundaries. Checks observe before and after effects. Concurrent writes outside
those observations remain possible. Automatic policy extraction remains unavailable.

The compact profile/question/answer extension avoids repeating semantic policy
interpretation and reconstructing unresolved decisions in a fresh session. Its
expected avoided API cost exceeds hashing and reading these small references;
whole conversations, catalogs and effective-settings snapshots are not copied.
Freshness follows consumed source projections and scoped source/input evidence,
not unrelated catalog generations or routine verification dates. Offline tests
show retained reuse and before-effect denial, without a measured provider-dollar
savings claim or live provider/GitHub execution.

Private decision reports are derived from retained policy questions, in stable
identity order, through status/wait/list/answer/resume. They expose proposal,
governing source, consequences, actionable options and exact answer scope without
a second report store or external publication. Answers share the workflow owner
boundary with continuation and the existing policy-control lock with gate
consumption. Current structural source facts/routes and governing authority are
checked before acceptance; the actual edit/publication/readiness consumer still
checks current assignment, selected evidence and original/current authority.
Clarification, action permission, semantic assessment, continuation and bounded
retry/recovery remain separate authorities. None substitutes for another.

Action questions additionally pin compact versioned local endpoint observations
inside their exact scope: logical/physical route, content hash, ordinary mode and
explicit absence. The controller derives at most 1024 distinct endpoints anew
before scoping an action and ignores caller observation fields. Existing question
IDs/digests anchor those facts; partial/newer/lost observations cannot repin old
history. Known-empty and unknown plans remain distinct. This projection avoids
reconstructing actual source facts from intended before/after effects, whose
identities may instead describe future work or remote Git blobs. Original/current
governing source checks precede even an identical answer's idempotent return.
Remote suggestion permission pins the proposed original-head transition; the
publication adapter's live checks, conditional send and exact post-effect receipt
validate the head advance. Other current source/PR/policy evidence stays binding.

New version1 controls retain per-question digests plus a fixed-size versioned
seal of the complete digest map and its count, including initial empty history.
Both maps and the seal commit in the same existing PolicyControl atomic write.
Paired loss of a question and digest, even down to empty maps, fails validation
against the retained seal without recreating questions. The accepted run pins the
history version at manager and retained CLI entry; it cannot silently downgrade
a version1 control to legacy version0. The seal is bounded consistency evidence,
not protection against coordinated replacement of the entire record. These
controls also retain compact content-bound references to immutable user-answer
artifacts inside the existing workflow directory. Original answer artifacts are persisted
before their accepted reference. An interrupted uncommitted artifact grants no
authority and only the same explicit answer may reconcile it. Every consumer
validates the original artifact rather than reconstructing user evidence from a
summary. Missing/partial/newer/damaged version1 history or seal fails closed
without rewriting questions, native results or allowances. The seal has no
separate write window: precommit failure keeps the prior control; a committed
replacement contains both history and seal, and uncertain replies reconcile by
reading it. Original-artifact interruption still requires the same explicit
answer. Missing/damaged answer originals are marked per question in reports and
block affected consumption, preserving known disjoint eligibility. Legacy embedded
originals stay readable and consumable without migration under their original version0 envelope.
For filesystem actions, an exact existing version0 question or attributable
native assessment selects its original scope representation. New proposals keep
current observed-source scopes. This comparison does not backfill historical
observations or change the accepted scope, answer, native identity or allowances.
A first answer to an old action question checks current governing authority and
resource routes; apply effects also check local preimage bytes, full modes and
rename/add target absence where representable. Other boundaries can describe
remote or future effects, so their producers must revalidate fresh consumed
evidence and conditional effects at actual consumption. An answer alone releases
no effect. Unknown source plans remain restrictive; explicit empty plans remain
usable. Version1 records never select this legacy representation.
Those legacy records predate the aggregate seal and do not gain its stronger
paired-loss detection; missing version1 seals are never backfilled as legacy.
Reports are transient projections, not persisted snapshots; originals contain only the exact answer and scope reference, without
conversation or settings copies. These small references avoid repeated policy
questions and reconstruction across restart. Freshness follows exact governing
and consumed scope, not elapsed time or unrelated sibling changes. No measured
API-dollar savings or atomicity against outside writers is claimed.

Each original excerpt is bounded by 4096 UTF-8 source bytes. Canonical JSON can
expand every control byte to six encoded bytes, so persistence validates the
actual encoded original before writing. The 64 KiB original-reader/CLI limit
covers both permitted excerpts plus compact identities and scope digest; invalid
UTF-8 and oversized inputs cannot leave an unreadable immutable original. CLI
and MCP answer admission share checks for raw UTF-8 and paired UTF-16 JSON
escapes before the JSON
decoder can replace malformed input or derive a source hash. Literal/escaped
U+FFFD and valid surrogate pairs retain their exact decoded UTF-8 statement.
Retained CLI entry validates routing/profile/question history without globally
consuming all originals; selected clarification/action consumers still validate
their exact original. Known disjoint loss remains a private report, whereas
ambiguous/partial routing blocks continuation before dispatch.


Typed validation-profile, flaky-test, external-documentation and integration-capability
knowledge extends the existing repository catalog with append-only raw histories.
Raw records preserve unknown types for recovery; selected records must pass strict
type, scope, provenance and payload validation. Existing immutable snapshots,
proof files, repository subjects, PR overlays, area revisions and locks remain the
storage boundary. Legacy snapshots retain their encoding without migration.
Unknown/corrupt selected evidence blocks consumption; demonstrably disjoint
unknown payloads stay isolated. Unreadable routing cannot establish isolation.

The normal prepared coding/review leaf path consumes selected revision pages in a
fresh session, validates current proof bytes and observation/expiry boundaries,
and live-revalidates only consumed Git/GitHub sources. Captured external-document
source URLs retain their original provenance and explicit version/digest/window
without being routed through GitHub-only discussion refresh. Directory retrieval
keeps conservative path overlap while honoring known condition/branch/version
exclusions before history, proof or expiry checks. The controller-authenticated
repository-context carrier keeps typed knowledge separate from governing
commitments. Record/revision/hash, source provenance, relevant area boundaries and
scope evaluation enter the same before-claim/before-acceptance freshness capture.
Only potentially applicable clauses contribute current area-boundary hashes;
disjoint alternative clauses retain their original record scope without tracking
unrelated area updates. Selective ancestry observation discards prior query maps
before collecting relevant commits, then recomputes against the requested revision.
Required documentation URLs have parsed HTTPS/host identity and reject raw
whitespace/control bytes without fetching remote content.
Unrelated catalog generations and foreign overlays stay outside it. Evidence
cannot configure validation, waive required CI, become SourceDecision authority,
resolve a human gate or grant connector/write/publication permission. No existing
claim, immutable result, question, decision or allowance is reset.

Small typed histories avoid repeated semantic interpretation of the same
observation; original large evidence remains in content-addressed paged proofs.
Compact consumed references reuse current task capture rather than introducing a
second state namespace or copying conversations/settings. Its expected avoided
analysis cost exceeds record/hash maintenance; expiry and consumed record, proof
or scope changes are the freshness boundary. Offline fixtures establish behavior.
Live documentation requirements use the scoped integration broker described
below and keep their own content freshness boundary.


### Integration preflight

Each invocation can select exact integration requirements. The original request
and compact per-task selectors live in the existing workflow control. A slot
binds its requirements before possible native execution or dependency blocking.
A resumed plan cannot drop a selected capability by changing configuration.
Completed independent siblings retain their original results and allowances.

Go probes the selected source before claiming native work. Authenticated
GitHub, Jira and private registered MCP/plugin reads distinguish presence,
permission and service availability. A discovery result alone grants no read.
The broker resolves trusted endpoints and credential references outside the
checkout and accepts only registered reads. A task receives a role-bound tool
with an exact preselected operation and no dynamic endpoint, tool or arguments.
The stable principal, source identity and bounded revision projection enter the
existing before/after capture and downstream action checks. Access changes
invalidate affected proofs and never authorize a fallback connection or write.

Persist only original selectors and hashes of consumed identity and source
revisions alongside the existing task evidence, without credentials or remote
payload copies. These compact records avoid repeating paid work when only
disjoint capabilities change. A fresh authenticated read is the freshness
boundary. Offline fixtures exercise transitions without provider quota or
authenticated requests. See [integration preflight](docs/integration-preflight.md).

Versioned documentation sources fix the repository or PR scope, endpoint,
product, version, transport and optional authenticated principal in a private
registration. A versioned URL or an exact publisher version response establishes
applicability. Complete bounded UTF-8 bytes are hashed before paged delivery.
Only the assigned source can be reread by a worker. The tool has a byte offset
input and never accepts a URL, new version, credential or governing direction.

Documentation observations attach typed source/version/content references to the
task's existing integration proof. Current read status and timestamps remain
outside that stable semantic identity. Revalidation rejects vanished access and
established source drift before work, acceptance, reuse and dependent effects.
A transport failure cannot prove a different document. The task's existing
dependencies isolate unaffected work.

The existing content-addressed proof store retains one original body per digest
and a compact first-observation receipt for each exact source/content pair.
Receipts follow the bytes, bind the repository and optional PR, and are
verified on read. Retaining a source once avoids reinterpreting an identical
document across sessions and preserves citations after a remote move or outage.
Historical proof remains a private diagnostic, and never supplies current
readiness or policy authority. No model savings are measured. See
[versioned documentation evidence](docs/versioned-documentation.md).


Repository setup and configuration admission are Go-owned. The existing scoped
settings and repository instruction-policy files retain their paths, formats and
precedence. Live read-only inventory preserves available scopes alongside explicit
malformed/newer/unavailable blockers. It includes selected original guidance,
validation location/exact Go recipes and discovered manifest/CI evidence,
environment presence and represented capability gaps. Discovery does not interpret
prose as permission, execute discovered commands or claim phase-3 adapters exist.

Sourced admission retains one immutable exact request/patch with changed-value
preimages and original/result revision hashes under existing configuration-history.
A compact applied receipt follows verified readback. These references avoid repeating
configuration interpretation and duplicate replacements after a lost response;
unrelated settings and whole effective-settings snapshots are not copied.
Onboarding keeps only the existing outcome envelope's source/scope/manifest revision
references and requirement observations. Full inventory expansion is a live direct
CLI/MCP read. Managed input snapshots keep source references; SDK delivery reloads
and validates original text transiently. Native originals retain their existing
separate evidence contract. Freshness is the original request/source/target, exact revision and
current authority. Pending operations reconcile exact original/result revisions;
divergent outside writes and damaged history block without reset. Applied receipts
cannot replay historical intent over later settings. Locks serialize Go writers;
finite pre/post reads cannot eliminate races with arbitrary outside editors.
No measured native API dollar savings are claimed.

Runtime preparation, managed capture/acceptance and direct SDK/continuation paths
consume current selected guidance and affected required prerequisites. Source
choice uses the compatible repository-only override; default/reset requires no
writes. Original source bytes and scoped hashes reach the SDK, while excluded
sources and unrelated nested guidance stay outside its governing projection.
Failed selected reads, explicit failed-refresh evidence and unavailable required
capabilities block affected work; unaffected scoped leaves can continue. Empty
default guidance preserves legacy inputs. Host priority and feedback-reply source
boundaries remain unchanged. Admission never supplies task identity, permission,
SourceDecision authority, flake waivers or new native budgets.


Governing setup discovery omits full inventory/settings/manifest expansion. A
validation preparation or refresh shares one command-local fresh snapshot across
its selected recipes; execution independently rechecks the applicable source and
requirement projection before and after every callback, including failed callbacks.
Original results and executor errors are retained, with any setup failure joined
to the executor error. Bindings resolve in the task working directory before
translation to inventory-root coordinates.
An ephemeral ancestor index replaces the guidance-by-expanded-path scan, with
memoized directory probes and deterministic projection work-count coverage. The
physical scope resolver is the existing bounded task-selection resolver, preserving
logical paths, physical
routes, escape/cycle checks and unchanged sibling isolation. Work-count fixtures
bound discovery per batch without using a global cache or timing assertions.
Zero-loader instruction-only SDK preparation resolves normal read-only default
locations; explicit location failures and malformed/newer settings remain errors.
Source-policy envelopes require all three exact fields; an absent policy cannot
be interpreted as the explicit-null legacy reset. Isolated decision investigators
receive a controller-private checkout context for repository-relative prerequisites,
separate from their empty native directory and broker-only tool permissions.
Compact prerequisite observations bind their existing managed capture before
admission, acceptance and reuse. Changes follow existing cycle/recovery gates;
source text, full settings snapshots and ambient guidance are not captured there.
Standalone MCP decision reads propagate their already resolved repository/upstream
context into isolated prerequisite setup and capture. Only missing SDK scopes are
filled. The upstream context is transient, excluded from Store serialization and
catalog identity; supplied scopes, authority policy and the shared SDK remain owned
by their existing callers.

New plugin envelopes mark exact JSON-number decoding to retain version identities
and large original integers across process reopen. Legacy envelopes keep their
original numeric contract and bytes; no history migration or permission change is
implied. The small marker prevents numeric reinterpretation from changing retained
assignment identity and repeating previously accepted work after restart.

Broker-only investigators retain their existing trusted bounded SDK context and
isolated directory. Their setup projection checks configuration/required
capabilities without loading repository guidance in that directory. Role text and
invocation options cannot select this boundary; ordinary workers continue to
consume custom source selections. Original broker, proof, authority and context
limits remain unchanged.


Development intake extends the existing plugin-runs envelope and Workflow control.
`develop` and thin `dk-develop` submit the same original Input through Start;
status/wait/list/cancel/resume retain E1 ownership and continuation semantics.
A versioned development admission pins its original normalized input digest,
repository/upstream, exact issue body/title and source version, and deterministic
line-sourced checklist candidates (or the full request/body/title when no checklist
exists). Original request text remains authority; issue text is requirement
evidence and grants no permissions. Local `link_pr` authority is explicit in the
original development options. The optional caller admission key distinguishes
intentionally new requests with identical wording; reuse of one key with changed
instructions/permissions is rejected. Exact normalized duplicate submissions
reconcile to the original accepted run under a cross-host admission lock. Recovery
uses list/status, never another start. No new task namespace or early PR identity
is created.

Admission source snapshots avoid re-fetching/reinterpreting an issue after a lost
response; they establish original requirements, not current issue freshness for
semantic work. The deterministic development controller rechecks repository
scope, original decision-policy stops and live setup blockers, then dispatches
the issue-alternatives prerequisite through the existing runtime. Go traverses
purpose assessment, each scoped whole-problem comparison and selection. The
existing skill behaviors, assessment/scoring/selection rules, engine task
checkpoints, SDK terminal receipts and completion checklist validators establish
completion. Every enabled implementation leaf under a development control must
pass the current Go gate. Verified alternatives can release an owned managed implementation child. Verified
implementation enters commit preparation, then explicit initial publication
when authorized by the original request. Alternatives and edit receipts alone
do not claim publication or full iteration readiness.

The existing control retains compact `go_issue_alternatives` proofs: requirement
digest, original task/outcome references, option IDs and sourced selection
references, plus the small original selection rule projection needed to validate
historical arithmetic. Immutable history is indexed by proof hash; reports and
native outputs stay in existing outcome/receipt artifacts. The freshness boundary
is the current issue title/body/criteria and selected repository/runtime evidence,
with checks before capture and acceptance. The GitHub update timestamp is omitted
from requirement identity. Explicit retry uses existing semantic refresh and
retained allowances, preserving original request/source identity and historical
results. This avoids repeating completed native analysis after restart or PR
association; offline call counts demonstrate avoided work, not measured savings.

Private selection questions use the same control transaction and answer transport
as policy questions, under `go_issue_alternatives_questions`, without modifying
the immutable policy profile. Their hashes bind task, requirements, comparison
and previous settled option. When reassessment follows a settled choice, the
question also binds the original immutable proof hash. Same-requirements source
refresh preserves that prior binding; an applicable answered question reuses its
original binding. Historical proofs are verified against their original outcomes
and native receipts even if current task rows have refreshed. Go compares exact
material design prose (approach, components, tradeoffs, edges and feasibility /
complexity / intrusiveness / recommendation rationale), independently of local
option IDs, scores and refreshed evidence. Changed design prose conservatively
requires a new sourced choice, including when an option ID is reused. Missing or
malformed original design evidence cannot establish continuity. Answers retain
exact sourced statements and one feasible option ID. A separate native resolution assignment must substantiate the
answer with evidence/checklist/rejection rationale. Missing answers pause affected
implementation, and automatic selection never prompts. A changed comparison
cannot use a superseded answer or silently replace a settled choice. Independent
eligible work retains its original checkpoints and budgets.

Scoped whole-problem comparisons use local option labels only within each report.
The producer and independent proof consumer require identical material design
content across their selected options; matching labels cannot hide incompatible
designs, and different labels do not reject an identical design.

Linked PR execution retains a private reference to the original development
admission, policy digest, policy control and source repository identity. Original
policies are evaluated separately alongside the later profile, with logical task
origins mapped back to their original scope and current source applicability
checked. Applicable original answers stay in the original control and are
projected separately as governing meaning. SDK delivery and reuse bind the
original profile, validation profile and selected clarification references. They
are not reconstructed from current settings or read from caller-supplied inputs.
Source writes, validation recipes and suggestion effects check both sets of
constraints; original CI restrictions and workflow stops still bind already
delivered capabilities. Unrelated scoped work remains eligible. No profile,
request identity, historical outcome or consumed allowance is replaced.

Every prepared linked assignment pins the exact consumed alternatives evidence
(including original proof, requirements, selected design and semantic sources).
Current checks must match that pin: a separate original-workflow owner settling
a replacement proof does not upgrade an in-flight assignment. Reattachment,
managed/SDK capture, already-delivered write and validation effects, acceptance
and reuse reject superseded evidence. Effect checks also observe the pin after
execution and retain an applied receipt if reconciliation is needed. A fresh
explicit assignment can consume the new proof; historical proofs, original
answers, rejected results and consumed allowances remain intact, without replay.

Initial absence is distinct from a present malformed authority record. A shared
typed reader validates the alternatives state, history and current proof on both
inspection and inside the locked retention transaction. Present null, scalar,
array, damaged or newer history fails closed and stays byte-preserved; an earlier
valid read cannot authorize overwriting later damage. The same presence rule
protects alternatives question collections and PR-origin references. Inspection
remains available, while refresh, selection, retention, routing and implementation
cannot reconstruct authority or consume new semantic allowances from damaged
records. Genuine first use and valid idempotent reuse remain supported.

`link_development_pr` / `develop link` is an idempotent local association under
the existing workflow owner lock. Original local-link authorization and current
repository/upstream scope are required; cancellation/whole-stop authority prevails.
The existing live PR/ref observer verifies actual canonical repository identity,
open/unmerged state and branch availability. Conflicting replacement is rejected.
The link retains only URL and historical head/base/time evidence in the existing
run envelope. Original Input.PR stays empty, control/task IDs and immutable
outcomes stay byte-identical, and PR task manifests are neither moved nor renamed.
The PR manifest retains only its original development request/repository reference;
the actual ownership router and implementation preparation consume the validated
alternatives proof through that reference. No transcript, duplicate report store
or new publication authority is introduced. Links made before alternatives finish
remain associations and cannot manufacture prerequisite evidence.
Lost local-write responses reconcile through status or the same link; no external
mutation occurs. GitHub reads are not an atomic snapshot; subsequent development
continuation observes the linked PR lifecycle again and cannot reuse the link as
current publication/readiness proof. Offline CLI/MCP process-restart fixtures,
source/authority failure cases and consumed-retry/interrupted-sibling fixtures
establish these boundaries without provider spending or live fixture mutations.

Development recovery listing is paged for all accepted forms, including unkeyed
requests. `list_workflows` / `develop list` returns at most 20 observations plus
`next_before`; callers pass it as `before` while retaining directory/intent filters.
The cursor identifies a validated run's immutable creation-time/ID boundary.
Newer runs do not shift that boundary; missing or out-of-scope cursors fail
explicitly. Intent-key filtering remains optional and occurs before pagination.
This is read reconciliation, with no start/resume or replacement admission.

An originally originless development request can bind an actual canonical
repository only through an explicit `repository` argument on its authorized
local PR association. The one-time repository reference stays beside the actual
PR link; original path admission, instructions, task/control identities, selected
validation and policy subjects remain unchanged. The source checkout must remain
originless or have exactly the bound origin; upstream changes and replacement
bindings fail closed. Managed workspace execution resolves that physical source
scope through its retained controller-owned source reference. Continuation checks
setup in both original and bound scopes and reobserves the real linked PR. Original
scoped answers retain their original policy subject after binding. This metadata
adds no native/edit/publication authority and cannot waive later stage freshness
or configuration admission.


Plugin admission now writes one compact `go_plugin_admission` routing reference
in the existing control at initial creation, before fallible policy/workspace
preparation. Its version, ID, normalized physical directory/skill/input digest,
optional caller key and creation time isolate an incomplete request without a
second store, transcript or settings snapshot. Preparation errors identify the
retained ID. Missing-envelope status/list observations are non-resumable and
never reconstruct original accepted inputs or rewrite control/workspace/native
history. Matching intent or caller key stays blocked; trusted routing can leave
unrelated work eligible. Unknown ID probes read atomically validated control and
never create a new directory/lock as synthetic history.

Legacy recovery uses existing fully validated workspace ownership when it proves
source and assignment. A queued empty control alone does not prove workflow
acceptance never happened: its accepted queued envelope may have been lost before
task admission. Scope-unknown legacy state remains explicit and can block further
admission; unknown artifacts, admitted history and damaged/newer evidence cannot
be skipped or silently reset. No missing-envelope observation supplies permission
to resume or replace accepted/native effects. These references avoid replay and
unrelated admission poisoning without moving existing identities or originals.

Local eventual-PR association canonicalizes accepted URLs through the existing
subject validator before comparison. Canonical-equivalent retries reuse the same
association receipt and original request/control history; live lifecycle, scope,
original authorization and conflicting-replacement checks remain mandatory.


Fork execution approval is an incoming-review finalizer capability, created only
by Go after a current reviewer stage and complete selected work report no findings
or blockers. Ordinary retained semantic reports remain historical artifacts, but
their normal consumed-input/native evidence checks must pass on each continuation.
Scheduled boundary reviews alone cannot grant this capability. Go captures a clean
checkout at the PR head, full discussion/thread evidence, selected governing setup
and recursive selected configuration before work, and rechecks them with owning
policy and PR lifecycle before dispatch and after observation. Explicit structured
analysis-only input and binding human gates withhold this mutation. Default full
review orchestration and candidate-disposition coverage remain separate ports.

Unfiltered paginated run discovery considers only current-head pull_request fork
gates with no jobs for the exact attempt and no pending deployments. Empty run
associations use the base repository's open-PR listing filtered by fork owner and
branch; exactly one result must match the reviewed head, branch, repository names
and numeric IDs. GitHub's commit-to-PR listing may also omit these fork commits,
so it cannot establish association in this case. Ambiguity or unavailable evidence
blocks approval. A final lifecycle observation bounds the remaining race; GitHub's
approval endpoint has no conditional head/attempt argument.

The existing publication journal owns original intent, errors and execution
receipts, deduplicated by PR/run/attempt even if review evidence references change.
Only compact report digests and exact original run/source identity are added to
that journal; no rendered review, settings snapshot or new namespace is retained.
This avoids duplicate execution approval and repeated paid review recovery after
an uncertain response. Freshness follows the original pins, current selected
review evidence and policy; a historical receipt never grants current readiness.
Verified operation references stay stable across continuation, preserving native
sibling reuse and CI dependencies. Read-only CLI reconciliation can observe an
original attempt after review freshness is lost, without granting dispatch.
An observed execution transition with jobs establishes execution permission only;
CI success remains unknown until the separate live CI gate succeeds. Offline
fixtures demonstrate recovery and freshness, not measured API-dollar savings.


The Linux CI race package timeout is 240 seconds. A verified earlier complete
suite used 172.539 of the previous 180 seconds; subsequent receipt and cleanup
regressions exhausted that package budget on late short-running alias cases.
The complete expanded suite remains required. Normal CI stays at 120 seconds,
macOS stays at 300/600 seconds, and product/native execution deadlines and
consumed task/retry/cycle allowances are unchanged.

Managed implementation effects extend each original native entry with immutable
intent/observation references in its existing results directory. The Go broker
applies one exact scoped regular-file add/modify/delete/rename/mode operation only
after shared policy and lifecycle checks. Read-only reconciliation precedes
workspace admission and recognizes the original before/after state without
replaying effects. Exact applied outputs enter the existing workspace ownership
chain; original source captures can be reused only after full tree/index proof
excludes foreign changes. The retained hashes/modes and compact references avoid
repeated native work after interruption, while original requests, reports,
claims and consumed allowances remain authoritative. See
[implementation effects](docs/implementation-effects.md) for bounds and residual
filesystem races. Development now reaches an actual implementation child after
verified alternatives, then commit preparation and explicitly authorized initial
draft publication; this does not complete the later iteration lifecycle.


Managed PR boundaries extend lifecycle reconciliation with controller-owned Git
integration. Plans in the existing workspace ledger bind original source,
ownership and parent identities to exact committed/index/working trees. Private
object refs retain original conflict and candidate evidence. Native Git computes
three-way trees off-checkout; bounded file effects and per-path index updates
preserve unrelated foreign work. Ref CAS retains every original ancestor. Applied
integration receipts extend the existing ownership chain. Receipt-derived foreign
exclusions override historical owned-path names in later plans, conflict proposal
admission and apply, including recovery; advancing Expected never grants authority
over preserved foreign bytes.

Actual editing, CI, publication and readiness routes supply the current accepted
Request. Conflicts use bounded path- and phase-specific read-only semantic children, native
originals and current setup/decision proof. Independent applicability assignments
never replace human permission. All apply/stage/commit permits are prepared before
effects; a transient controller-only transition rechecks original authority while
recognizing only exact already permitted physical postimages separately from
stage/index and committed action content. Immutable phase repair references
preserve successive head/target and working/index outcomes. Missing or partial evidence
cannot reconstruct that capability. Proven disjoint assignments retain original
native work and allowances; unknown or changed consumed inputs remain restrictive.

Recovery compares exact files, index, refs and parent identities before another
attempt. Partial effects are uncertain and never replayed. Narrow integration
publication uses the existing journal and original push authority, retains native
execution evidence even on uncertain sends, and observes reachability before any
retry. New local integration revisions cannot inherit old remote-head CI/ready
proof. Publication requires a descendant of the retained expected remote OID and
an exact existing-ref Git lease; deletion or movement at negotiation rejects the
send. Complete versioned native stale-lease rejection plus current lifecycle/ref
proof can retire that exact intent as sealed not-applied, enabling fresh compatible
head integration without replay. Ambiguous or missing evidence stays pending;
original task authority and allowances remain binding. GitHub pre/post observations
remain separate: they can detect observed mismatches but cannot detect every ABA change or provide an atomic transaction
across Git, GitHub and outside writers. Full iteration orchestration remains
later work. Commit-series preparation and explicit initial publication retain
their own separate gates. See
[external integration](docs/external-integration.md) for bounds and recovery.

Inner managed-effect lifecycle checks never re-enter integration while holding
physical source locks. Newly observed remote movement returns to the outer
controller after lock release; compatible, proven disjoint integration can then
continue a not-applied effect or preserve an already accepted one without
repeating native work. Original captures, current gates and consumed allowances
remain unchanged. Stale unapplied conflicts/resolutions use a separate
superseded disposition, preserving incomplete originals and accepted proposals
without treating them as complete postimages or authorizing stale output reuse.

Commit preparation extends the existing workspace ledger with content-addressed
plans, native assessment references and exact index/ref receipts. A HEAD-derived
private index contains only current accepted owned postimages; the checkout
index copy retains foreign entries. Whole-series validation precedes an exact
ref CAS and owned-only index installation. Recovery observes original physical
parents, file/index bytes and commit objects before another attempt. Mixed
outcomes remain uncertain without replay or renewed task budgets.

Bounded intermediate rewrite steps participate in compound action applicability
without replacing current physical source observations. A dedicated sourced
history-rewrite action permit is independent of ordinary commit authority.
Every source commit maps to a resulting author/date/trailer identity, and the
final tree equals the original plus accepted owned changes. Original/candidate
private refs preserve recovery objects; receipts do not adopt unchanged foreign
source paths. See [commit preparation](docs/commit-preparation.md) for supported
policy syntax and explicit restrictive cases. Authorized initial publication
then uses the existing publication journal, followed by the selected iteration
and any separately authorized readiness transition.


Initial publication extends the existing operation adapter with original
`development.initial_publication` authority, exact absent-ref/existing-ref Git
leases and independent ancestry checks. Its before-PR lifecycle observer reuses
the actual integration controller and scoped repair/apply/stage/commit/push
gates. It never invents a PR identity to enter those controllers. Go verifies
current open-draft source/base/head readback before manager association, retaining
the original development ID, native task proofs and consumed allowances.
Observed source existence is retained in that original workflow control before
collision or read failures can end an attempt; later absence remains deletion.
Pre-PR integration never enumerates unrelated PR publication operations.
Retained effects validate their original base before compatible current-target
integration. Attributable pending draft creation is reconciled before preparing
its required merge push; exact current readback still controls completion.
Integration and publication derive their permission-bearing request scope from
one helper, preserving original task/root/origin policy matching.

Publication authority also revalidates the exact captured implementation setup
and its original decision/knowledge query at send and reconciliation boundaries.
The current managed result must name the commit plan's original native result;
its applied source intents bind the consumed query and selection. Revision or
live-proof changes block acceptance without replaying semantics or renewing
allowances. Accepted source/commit/integration receipts retain their separate
continuity roles instead of becoming new semantic input snapshots.

The journal owns immutable dispatch intent and a bounded original native-result
artifact; compact response references and a sealed original receipt avoid
reconstructing or repeating uncertain sends. Missing attribution cannot be
replaced by discovery of a matching PR. Only an undispatched stale draft
preparation can retire after accepted integration. Pending sends preserve their
original uncertainty. Complete, valid metadata for the original subject is
classified before payload comparison and target-ref enrichment. Original native
create results, standalone receipt reads, initial/later lifecycle reads and final
association therefore retain observed closure, merge or source deletion even
when payloads disagree, ancillary reads fail, or the next response is restored.
Second native ref reads also retain observed deletion. Malformed/foreign subjects,
missing lifecycle/source fields and transport errors remain unknown rather than
known stops. An empty source ref with a non-null repository is malformed; a
validated explicit null source repository is deletion evidence. General PR
evidence callers retain metadata-plus-target semantics.
Restoring external state cannot revive stopped authority. Original authorized
first-ref absence remains distinct. A required nullable body response permits
explicit null only for the originally requested empty string; missing/other
types and nonempty mismatches deny. Native request/raw proof stays exact.
Current reads and Git leases cannot create a cross-service transaction or exclude
every ABA race. See [initial publication](docs/initial-publication.md) for input,
record bounds, recovery, supported repository scope and residual uncertainty.
Initial publication alone does not establish full iteration, CI success or ready.

First-code development now continues automatically after verified publication.
The manager saves the existing development PR association and original result
before re-entering its same admitted runner. This write uses the original run
envelope and existing PR-origin reference: it avoids repeating paid implementation
or losing uncertain publication attribution on restart, without another store or
derived completion marker. The stable `original-id/pr-iteration` child executes
the actual `dk-pr-iter` ownership handler and configured task/finalizer plan in
the original workflow control. The original repository manifest remains the sole
budget authority: the PR manifest retains a controller-owned reference derived
from its development origin, and the original owner retains the matching PR
subject. Claims lock the PR destination before the original owner; the owner never
locks destinations. Reservation receipts in the original manifest bind subject,
task, fingerprint, attempt ordinal and all process options. A failed PR claim write
can replay only that exact reservation, while distinct retries, refreshes and CI
work remain charged. Continuation and refresh consult the same original runs,
including stricter limits and explicit allowance history. Missing or damaged
bindings fail closed; counters and run snapshots are never copied. Pre-PR originals keep
their original subject; post-draft managed effects recover in the associated PR
subject before admission. Original alternatives recheck their original repository
query scope, while each later assignment separately consumes current PR overlays.

Freshness follows current requirements, selected setup/decision evidence, source
and native captures, original permissions and live PR lifecycle. A historical
association or initial receipt never supplies current readiness. Only the
applicable original issue comparison reuses its proof; independent PR architecture
and custom comparisons remain selected obligations in preflight and execution.
Typed child terminal failures are retained before optional aggregation, including
all branches of joined errors, and stop further work under original authority
even after restoration. A stop-only guard cancels the live joined iteration;
already delivered source/validation capabilities independently recheck the
original durable stop, and stopped SDK results cannot establish completion.
Original applied-effect receipts still reconcile under bounded recording grace.
Missing or unsuccessful selected tasks, optional obligations, validation, human
decisions or finalizers leave iteration incomplete and the PR draft. With
original `development.manage_readiness` authority, the
[readiness controller](docs/development-readiness.md) checks complete iteration
evidence against the current published head before dispatch. The
[standalone publisher](docs/pr-publication.md) admits separately authorized PR
actions. Existing checkpoints and journal receipts retain uncertainty and
consumed allowances. Offline fixtures prove recovery behavior.

## Scoped flaky-test evidence

Collect named Actions failures from an exact repository, workflow, job and
attempt. A direct supported Go test step must have complete named outcomes for
every failure. The existing typed knowledge catalog keeps append-only flake
evidence with exact test/signature, source scope, issue and supporting
attempts. Issue proof bytes are retained through the existing evidence store.
The catalog prevents repeated discovery and reconstruction of candidate
contexts across sessions. Current issue state and bytes, scope and native
attempt logs are independently re-read before use. Repeated observations
consume a compact proof digest in the existing publication journal, not a
separate state store or another rerun budget.

The classifier can identify an exact known flake without approving CI. It
rechecks the same source and attempt immediately before any authorized failed-job
rerun. Changes after the last read remain observable races. Required checks and
actual new-attempt success stay independently required. A lost response
reconciles read-only against the original run and attempt. Existing descriptive
knowledge remains readable without becoming a retry proof.

## CI diagnosis and focused repairs

The development `dk-ci` handler returns terminal failed rounds to a Go repair
controller. Bounded raw GitHub resources are a separate typed API capability:
JSON-only API calls cannot silently decode logs or archives. Collection validates
job head, run, actual job attempt, name and terminal conclusion, then delivers
failed steps, capped log prefixes with truncation flags and artifact references.
Native diagnosis is a read-only semantic assignment with complete named failure
coverage. Unknown/unavailable evidence remains incomplete; rerun classifications
never relax successful-check requirements.

The original workflow control retains compact `go_ci_repairs` reservations keyed
by PR, head and workflow attempts, their stable task identities, completed native
implementation references and publication operation paths. This avoids repeating
paid editing or resetting a consumed repair after session interruption. Native
originals/captures and managed-effect receipts stay in their existing task store;
commit preparation and the publication journal remain the effect owners. The
three-round ceiling tightens to lower owning fix limits and never increases on
resume. Existing native retry/cycle allowances remain independent obligations.

Managed repair writes consume an exact failed-round fence at admission and each
source effect; commit effects recheck that fence. Remote formatting replacements
bind exact source commit/tree and original regular-file blobs/modes. A bounded
ZIP decoder rejects ambiguous archives and unsupported effects before launching
the managed assignment. Formatting output is verified again before acceptance.
Go never invokes a local formatter to generate that replacement.

Repair publication rechecks current owning push permission, decision actions,
workspace ownership, original commit assessment and live PR identity. Pending
intent is durable before a leased descendant push or one workflow rerun; recovery
only observes pending effects. Fetched and reobserved descendant ancestry proves
an original repair push; complete native lease rejection proves no effect. Router
envelopes defer integration until their owning fix context can reconcile pending
CI effects, preserving original commit attribution. Reruns require the actual next
attempt and preserve
observation deadlines. Every push/rerun returns to exact-head/attempt CI waiting.
GitHub lifecycle reads and Git CAS remain separate observations. Successful new
CI does not make older native reviewer outputs current, nor does this controller
supply general readiness or mark-ready dispatch. Offline native/Git/API fixtures
exercise real managed edits, commits, pushes and exact-head readback without
provider spending or external mutation.

Managed associated development fix plans now wrap those controllers in a bounded
fix/validate/review loop. The original workflow control holds only compact repair
identities, finding/revision digests and native/publication references. Existing
task captures own the immutable assignments and originals; their original budget
manifest remains the sole native retry/cycle authority. Recovery reconstructs an
unfinished assignment before new source admission and reconciles pending pushes
without resending. Required postrepair validation is reconstructed on continuation.
Independent current-source verification supplies per-finding dispositions; only
their dependency projection changes. Historical boundary receipts never become
current code coverage. A fresh revision observation gates final acceptance after
affected task refresh, with scoped siblings reusing valid originals. See
[fix cycles](docs/fix-cycles.md) for the state/freshness contract and offline limits.

The complete CI inventory and race checks remain selected. The preceding merged
change's stable Linux race job took 43m08s and its ARM job took 13m39s, leaving
less room than the new multi-round fixtures require within 45m/15m job limits.
The added fix-cycle and CI-repair parents run in separate complete-inventory
commands; shared race groups contain at most 12 parents. A measured partial race
run spent 1458s in 21 isolated parents and 463s in 13 shared groups. Together with
the complete nonrace timings, this projects a 56–63m full race job after the
CI-repair family is isolated; that range is an estimate, not a completed run.
An 80m whole-job allowance supplies about 25% margin above its upper end. A later
ARM run reached its 25m aggregate limit with 43 of 44 inventory groups retained
and all 45 completed commands successful; its full coverage remained incomplete.
ARM nonrace now has 35m. Go 1.22 completed in 28m51s with only 69s left under its
30m allowance, so it now has 40m. Individual package timeouts and
product execution/observation budgets are unchanged. These are fixture-capacity
allowances, not evidence of shorter live development latency.

The native Cargo smoke parent has its own first command before other packages
and workflow runtime fixtures. Cargo/compiler folio waits exceeded its former
20s caller allocation even in that first position; ordering was insufficient.
The positive fixture now starts each fresh task with a 60s caller allocation for
real offline compilation inside the controller, below the unchanged two-minute
production governor. A separate blocked native Cargo fixture proves a shorter
4s caller deadline, started/joined execution, parent/child cleanup, truthful
terminal receipts and receipt inspection without replay. Existing cancellation,
deadline and uncertain-execution negatives remain required. No retained task
budget is renewed. The storage cause remains unproved; there is no warmup or
retry. The planner fixture verifies priority and exact-once coverage.

## Feedback and selected finalizers

Associated managed fix plans collect the complete paginated inline threads,
review bodies and issue comments. Go gives each source a stable child task ID;
content changes refresh that task under the original manifest allowances.
Assessments emit focused findings into the existing independently verified
fix/validate/review loop. Answered and non-actionable assessments have a separate
native answer verification. The original task store owns their captures, native
receipts and immutable output; feedback publication handoffs hold compact proof
references instead of copies of the source conversation. Ordinary aggregate
child reports retain the existing workflow outcome contract.
These references avoid repeating paid analysis and locating uncertain replies
on the next session. Their freshness boundary is the actual selected source,
feedback item, governing decisions, configuration and execution contract.

Feedback defaults to the complete source scope. Explicit `feedback_bindings`
map stable source IDs (`thread:GRAPHQL_ID`, `reviews:DATABASE_ID`,
`comments:DATABASE_ID`, or `inline_comments:DATABASE_ID`) to ordinary `paths`
selections. These accepted scopes govern capture and native tools together;
thread location alone never proves that other files are irrelevant. Each
assessment consumes its own freshly collected feedback item rather than the
whole conversation. Unchanged sibling originals and their allowances survive
other feedback changes. Controller-published replies are excluded from the
original source projection by their journal identities; pending exact
actor/body matches permit reconciliation without asserting successful delivery.

Selected description, prose and full-series commit finalizers execute their own
managed assignments and independent verification. Nonfeedback verifiers consume
the producer's original invocation, effective options and resolved semantic
behavior matched to its captured fingerprint. These are assessment criteria;
the verifier retains its separate read-only role. Explicit input selectors keep
the mandatory current description metadata through both preparation and execution.
Commit assessment first runs
the existing deterministic whole-series policy validator and consumes every
reachable commit. Decision and validation finalizers consume their existing
current domain-controller proofs. Unknown domain-controller completion contracts
block. Selected custom semantic leaves retain their ordinary captured native
completion contract. No selected finalizer inherits completion from another
stage. Generated feedback authors and verifiers retain the actual feedback skill
boundary and original additional instructions. Resolved reply behavior honors
complete replacements. A separately verified no-reply assessment can complete
without a publication operation; a selected reply stage owns omission even when
an earlier address assessment proposed an answer. Finalizer reports retain their
own applicable proof; findings, missing native receipts, failed checks and
unresolved concerns remain blockers.

The fixing publication stage consumes controller-authenticated verified answers
and description fields through the existing publication journal and native
GitHub adapter. Before dispatch and after observation it checks the original
managed captures, both native outputs, current permissions, scoped decision
authority and the live PR lifecycle. The verifier original must name this exact
producer receipt, candidate and digest. Within one authorization evaluation,
payload and path checks reuse the immutable assignment and effective report just
validated; every later evaluation repeats the freshness checks. Thread resolution
is a separate journal
operation requiring an actually observed verified inline reply plus the distinct
`resolve_threads` permission. Pending sends reconcile their original effect;
neither restart nor missing response permits replay. Historical verified replies
can acquire current-prerequisite receipts after compatible head or metadata
movement only by observing the same exact existing reply; their send allowance
is never renewed. Unknown registered controllers selected as finalizers are
rejected before executing without a completion contract. GitHub supplies no atomic
current-head precondition for these endpoints, so pre/post reads expose the
remaining race. The [managed readiness controller](docs/development-readiness.md)
checks selected finalizer evidence at its own completion gate.

Standalone publication admits one exact action from the retained MCP root
envelope. The journal binds that action to its workflow ID and payload digest.
Current operation checks consume numeric actor and recipient identities, the
reviewed head and base, the live target tip, and existing decision policy
resources. Managed feedback keeps its separate controller-authenticated
finalizer proofs. Standalone thread resolution follows a separately verified
reply and attributes the observed resolution to the authorized actor.

A separately authorized merge uses a read-only configured native review
followed by independent verification. Reusable results stay in their normal
native task receipts. The journal carries compact consumed evidence references
so a restart can recover without repeating valid paid review or duplicating a
write. Reviewer configuration, checked-out source, PR discussion and pinned
revisions bound reuse. Current check and review-state evidence stays separate
from the native review. GitHub offers an exact-head merge precondition. Recovery
uses the actual merged actor, revision, method and commit parents to detect a
raced target or unrelated merge. See [authorized publication](docs/pr-publication.md).

For plans selecting feedback/metadata/decision work, the fix round revision also
observes the original feedback-item projection and current decision catalogue.
Own metadata/reply effects therefore converge before iteration acceptance.
Existing stable per-PR maintenance assignments refresh changed PR-proof inputs
only under the original owning fix authority and retained allowances. Their
original controller capture is read in place through the ordinary task refresh
validator; semantic, policy, setup and execution controls remain governing.
Other source-only fix plans keep their existing revision boundary. Catalogue
movement can require another Go round while unchanged selected semantic scopes
continue to reuse their original outputs.

The complete CI planner isolates all fourteen native feedback/finalizer parents
and the union of 53 whole-parent exceptions, including three added on main. The
former unsharded aggregate allowances were 150 minutes for race jobs, 75 minutes
for Go 1.22 PR nonrace and 70 minutes for ARM PR nonrace. The measured
pre-change full-profile baselines were 73m01, 30m03 and 25m20 respectively. New
multi-round fixtures and planner orchestration need additional aggregate
capacity; every original per-command, controller and native deadline remains
binding. Final source-specific coverage and runtime evidence comes from CI.

Generated feedback producers, independent verifiers, description authors and
commit organizers participate in the existing applicable-decision selection,
including empty selections. PR-overlay decisions invalidate only affected scoped
assignments; a changed governing repository decision can also invalidate the
original whole-issue alternatives and all assignments consuming that authority.
Description assignments capture current title/body. Only exact observed own
journaled output projects back to its consumed original; external content changes
refresh both author and verifier rather than being adopted by a stale write.

The main feedback parent retains all three locations, real repair and publication.
A separate one-source parent retains actual reviewed repair, unchanged restart
with original allowances and proof-negative checks. This keeps both complete
controller paths within their individual command limits. Scoped real code repair
and later feedback-only refresh also use separate parents; both retain original
producer/verifier identities, and full-series assessment remains selected. Changed-source
metadata refresh and unchanged-source metadata rebinding use separate one-source
parents; the feedback-only parent retains direct changed/unaffected siblings. The
compatible external-commit parent selects full-series and reply finalizers while
dedicated metadata parents retain description publication.

The feedback fixtures use local Git operation deadlines. Their observation monitor
is profile-aligned: 120 seconds nonrace, 230 seconds Linux race and 590 seconds
Darwin race, clamped to the actual parent test deadline minus five seconds for
cleanup. This monitor does not change production/controller/native budgets or the
existing 120/240/600-second outer command gates. The previous 120-second race
monitor failed on actual CI before the outer 240-second gate; that failed source
is retained as evidence, not a passing full-profile result. The four publication-recovery windows are separately isolated parents, preserving
their shared fixture and every assertion. Subtracting the old recovery parent
from each measured baseline, then adding four replacement command ceilings and
fourteen new feedback parents, gives planning totals of about 142m03 race, 65m01
Go 1.22 nonrace and 60m29 ARM nonrace before remaining setup. These are conservative
command-ceiling projections, not measured final-profile durations; the aggregate
allowances left orchestration and capacity margin before sharding. Current main
runs twelve stable-Go race shards and four Go 1.22 nonrace shards on pull requests;
manual/main/nightly CI uses eight race shards per Go version on Ubuntu x86-64.
Explicit release inputs add native ARM and macOS. Every shard retains its current
80/40/35-minute race/Go 1.22 nonrace/ARM nonrace job allowance, and a final coverage
job checks the exact complete union. All command, production and native limits
remain unchanged. Historical unsharded timings do not prove the merged sharded
head; that head requires new complete CI and raw union audits.

Own-description projection reads the exact original accepted assignment from the
existing immutable attempt/capture history, including while that task refreshes.
It matches the journal's producer fingerprint and native receipt and requires
current metadata to equal that original plus the exact journaled fields. Historical
assignment lookup supplies no current completion proof; every publication still
validates the current producer, verifier, scoped inputs and permissions normally.

Finding-disposition projection preserves typed child outcomes while retaining
controller-owned answer references. JSON-cloning the aggregate child list changes
its runtime representation and therefore its finding ownership identities; that
caused repeated verification rounds during interrupted publication recovery. The
projection now assigns aggregate fields directly into an independent report map.
A deterministic identity/removal regression and all four real recovery windows
cover convergence without changing revision, freshness or completion checks.


## Unit and component test boundaries

Pure feedback, description and finalizer-proof validation is separate from
execution. The feedback coordinator receives assessment and verification
collaborators; the runtime supplies the existing engine and managed proof service.
No alternate execution mode, persisted state, permission or freshness rule is
introduced. Unit tests cover decision branches directly. Component tests use the
actual store, capture and receipt validators with an in-memory semantic worker,
including unchanged reopen, scoped invalidation and producer/verifier identity.

Five repeated full-development feedback cases are replaced by these focused
checks and the existing publication components. Real Git, filesystem and process
contracts remain local adapter/component coverage. Former opt-in live-provider
and live-GitHub checks are offline components; automated tests require no
credentials or quota. This changes test evidence scope, not provider enforcement
or live execution semantics. See [testing](docs/testing.md).

Every top-level test participates in the parallel scheduler; independent table
cases own their fixtures and run in parallel too. Environment-changing feedback
components run in isolated children with parallel parents. Ordered actions within
one retained-state component remain ordered. `TestTestsRunInParallel` checks each
top-level test's own parameter for a direct parallel call or the established
isolated-process gate, including platform and build-tagged sources. Nested,
conditional, deferred and goroutine calls do not satisfy the parent. The separate
component architecture check rejects direct live SDK/GitHub adapter construction.
The complete CI inventory remains selected, with obsolete parent exceptions
removed from the shard planner. Test scheduling and controller decomposition
create no durable state and claim no measured native API-dollar savings.

## Managed development readiness

The owning development controller prepares readiness after the current iteration
succeeds. The original permission and scoped policy are distinct from initial
publication. An intent pins the exact PR lifecycle, head, base and target, and
holds digests of selected lifecycle checkpoints and current CI attempts. Both
dispatch and later live resume revalidate the selected original outcome, native
receipt and applicable local execution evidence. Local repairs keep an original
process receipt and the tested source projection before commit. The existing
leased push guard compares that proof with the actual committed checkout.

Ready and draft use the existing publication journal. Recovery observes the
immediate ready/draft transition and its authenticated actor in GitHub's
timeline. It never resends an uncertain request. GitHub supplies no head
precondition on these mutations and cannot identify two indistinguishable actions
from the same identity in the same interval. Readback rejects a stale head even
if it established that a transition occurred. On verified staleness the owning
workflow returns its previously established ready state to draft. Unavailable
live evidence suspends current readiness until it can be positively observed.
