# Bounded fix, validation and review cycles

A managed associated development request routed to `dk-pr-fix` enters a Go-owned
cycle controller. It runs the configured tasks and historical start/end reviewers,
verifies reported findings independently, assigns confirmed problems to a managed
implementation child, prepares its owned commits and publishes with the existing
leased-push journal. Workers use the supplied source and validation tools, perform
their bounded assignment and report concerns. They do not own Git, PR state,
retry scheduling or publication.
Raw SDK workers retain their bounded single-plan execution and proof checks;
automatic cycles require the original managed task, workspace and budget stores.

A failed deterministic local check can enter verification only with an actual
started/joined nonzero execution, current inputs and an execution-receipt reference.
Admission errors, skipped checks, cancellation, unknown effects and unresolved
concerns remain blockers. Verification must give one sourced disposition for every
finding. `unverified` and missing/duplicate dispositions prevent repair and
completion. Confirmed findings require an actual owned repair commit.
Disposing of a source finding never disposes of an executed validation failure or
an independent required task error. Those failures return without an automatic
unchanged round or another paid verification.

After publication of a finding repair, CI mode observes the published head and actual workflow
attempt through `dk-ci`, including the existing diagnosis/repair/rerun controller.
Before committing or pushing a local finding repair, the controller runs every
accepted targeted test and any local validation recipe selected by the fix plan.
Without a selected test it requires the registered local `go-suite` adapter.
A confirmed executed failure enters the bounded repair cycle
without committing or pushing that candidate. At push the controller compares the
committed tree and current validation inputs with their original process receipts. Unsupported adapters block. Broad local
execution remains denied under an original CI constraint. The ordinary validation
broker retains process output, execution receipts, source/tool freshness and its
separate environment assertion requirement for reuse.

A changed head, base, target or workspace tree sends the selected plan through
freshness admission again. Source/input bindings retain valid siblings, while
affected semantic tasks use the existing refresh mechanism and consume the
original development manifest's cycle allowances. Completed start/end reviewers
retain their historical identity and immutable result. A current-source
verification may project a resolved or false-positive historical finding out of
dependency reports with a compact native-evidence digest; it never rewrites the
original. Historical reviewers alone cannot establish current-head code review.
Query-only source-scope expansion does not change a historical phase's identity;
its selected commitments, knowledge, revisions and proofs remain governing inputs.
At least one successful ordinary selected reviewer is required. A registered
external reviewer follows the same [schedule and verification rules](independent-reviewers.md)
and contributes coverage only with terminal evidence for the exact pinned PR.
Final iteration acceptance compares the controller's reviewed revision with a new source/lifecycle
observation, independently of historical initial-publication evidence.

Selected implementation actions use the existing governed historical-obligation
identity after completion. Their original native result remains an applied action,
while ordinary selected reviewers must refresh; changed authority, assignments or
execution controls cannot reuse that historical identity. In CI mode an owned edit
is committed and leased-pushed through the same publication controller before a
second implementation assignment. The newly published head must pass the ordinary
terminal-round observation. Local development with readiness authority publishes
selected edits only after successful local validation. Publication retains the
selected task's native reference and does not repeat its source action.

The existing original workflow control stores `go_fix_repairs`: version, tightening
limit, and a per-repair task identity, original revision/finding digests, immutable
implementation reference and publication operation path. Native assignments and
original findings remain in the existing task captures. Recovery reconstructs an
unfinished repair from that capture before admitting another revision, reconciles
pending journal effects without resending, and re-enters required postrepair
validation. This compact index avoids repeating completed paid edits; its freshness
boundary is the original capture and the live source, policy and PR observations.
It does not copy task counters or replace the original manifest's retry/cycle
ledger. Damaged originals, uncertain effects, exhausted native allowances and
stricter original limits remain binding across restart.

Recovery of an original verified push uses that journal's observed receipt rather
than preparing its old commit again at an advanced local head. A sealed native
lease rejection permits the existing integration controller to publish a combined
descendant. Remote ancestry must prove that descendant contains the original repair;
the rejected operation remains retained and is never resent. An unchanged unsent
preparation can instead finish its exact original dispatch.

The deterministic fixtures exercise the same incorrect Go function through failed
local regression execution and simulated exact-head CI, real managed file effects,
native Git commits/pushes, current-source reviews, historical findings and restart.
They use isolated state, simulated model/GitHub providers and a local bare remote;
they do not establish live provider support or measured spending savings.

Selected unavailable finalizers still block preflight. The
[managed readiness gate](development-readiness.md) consumes the current accepted
iteration. The [standalone publisher](pr-publication.md) handles separately
requested actions.
Git leases and GitHub pre/post observations are separate finite checks, so they
cannot provide an atomic transaction across Git, GitHub and outside writers.
