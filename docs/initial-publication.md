# Initial branch and draft publication

After accepted managed implementation and commit preparation, Go can publish the
first branch and create its draft PR. The original development request must opt
in before work starts:

```json
{
  "managed_workspace": true,
  "development": {
    "link_pr": true,
    "initial_publication": {
      "version": 1,
      "base": "main",
      "title": "Fix parser",
      "body": "Fixes #7\n"
    }
  }
}
```

These fields extend the complete [development input](development-requests.md).
The title, body and base are exact original authority; issue text, model output,
external knowledge and a later answer cannot invent that authority. Unknown,
partial or newer publication objects are rejected. The supported source is the
managed `dk-workflows/<original-workflow-id>` branch in the original repository.
Fork creation and an arbitrary existing source branch are outside this path.
Without the opt-in, verified commits stop at the explicit `draft` prerequisite.

Go rechecks the original admission, accepted implementation and whole commit
series, current repository write permission, lifecycle, policy sources and scoped
human gates before each mutation. Push and PR creation have distinct action
answers. Integration also checks its apply, stage and commit gates. An answer
records a choice; it does not resume work or replace stale evidence. Targeted
tests and necessary compilation remain available; broad validation follows the
retained CI policy. See [decision policies](decision-policies.md).

The first push uses an exact absent-ref Git lease. A branch collision is not an
invitation to adopt or overwrite it. Each observed source existence stays in the
original workflow control, including a collision before any publication intent.
Later deletion cannot become permission to recreate it. Later updates require both an exact
existing-ref lease and an independently verified descendant of the expected
remote commit. Retained push effects reconcile against their original base
before a newer target is integrated. Compatible head or base movement enters
the existing [integration controller](external-integration.md), preserving both
ancestries and foreign work. An attributable pending draft creation can retain
its original effect before the separately leased merge push; completion still
requires current exact draft/head/base readback. Foreign PR operations in the
shared journal remain untouched before this request has a PR identity. A create
response can report a source commit that moved before GitHub processed the
branch-name request. The controller validates that returned commit against
freshly fetched source history before integration; the final head must preserve
both the approved work and the returned source history. Missing or unrelated
returned commits remain uncertain, and an observed source deletion remains a
stop after restoration. Conflicts require bounded native semantic repair and current
human permission. The controller refreshes affected head/base proofs before
publishing; prior CI or readiness evidence cannot cover a new revision.

The existing publication journal retains an immutable request and intent before
dispatch. A sibling immutable native-result artifact binds the operation and
request hash to the original command or API result. Journal responses contain
compact digest references, and the first observed receipt stays sealed alongside
later current readback. These references avoid repeating native work or
reconstructing a send after interruption; they are not transcripts, settings
snapshots or measured API-cost savings. GitHub CLI evidence retains actual argv,
directory, payload hash, process outcome, bounded raw stdout/stderr and complete
stream counts/hashes. Native API stdout retains at most 1 MiB; stderr and each
display retain at most 64 KiB. A native-result artifact is bounded to 4 MiB.
This accommodates the admitted 64 KiB body, JSON escape expansion and ordinary
response metadata without changing shared project-output limits. Unexpected
responses beyond those bounds remain uncertain; truncated output cannot
establish a create result.

Restart reconciles the original operation before another send. An attributable
successful push or original PR-create response can close a receipt gap through
exact current reads. GitHub has no atomic idempotency key for PR creation: if the
original response is missing, finding a matching PR does not prove this request
created it. The operation stays uncertain and is never resent or replaced.
Missing, changed, null, partial or newer proof remains restrictive. A prepared
draft superseded by accepted integration can retire only before any intent or
native result exists; the original preparation remains in history. Pending
operations cannot use that path.

Completion requires current readback of the original **open draft**, exact
repository/source branch, base branch and verified first-code head. The manager
then binds that PR to the original development identity and task history. The
original request still has no invented earlier PR. Original native results,
commit receipts and consumed retry/cycle allowances survive association and
repeated continuation. Publication authority revalidates the implementation's
captured setup and exact original decision/knowledge query before sends and
receipt reconciliation. A changed selected revision or live source proof blocks
acceptance even if alternatives consumed different evidence. Missing query or
native attribution stays restrictive. Accepted commit and integration receipts
remain separate source-continuity proofs; they do not create new implementation
inputs or reset reassessment allowances. Provider success, a branch push,
a PR number or a closed,
merged, ready or mismatched PR cannot establish completion.

Complete, valid metadata for the original PR establishes an observed closure,
merge or source deletion before payload comparison or target-ref enrichment.
This includes the original native create result, the standalone post-create
receipt read, initial and later lifecycle metadata, and final association reads.
A later payload mismatch, target-read error or restored response cannot erase
that stop. A second native ref read can also observe a previously present branch
being deleted. Reopening or recreation cannot revive the original authority.
Malformed or foreign subjects, missing lifecycle/source fields and transport
errors remain unknown; they do not establish a terminal stop. An empty source
ref with a present source repository is malformed. A validated explicit null
source repository establishes deletion. General PR evidence
reads still report target-ref errors with their returned metadata. Original
first-push absence remains separate.
Permission loss and unavailable API/readback remain blocked or uncertain.
They do not renew publication authority. Git leases protect the ref update, but
Git and GitHub do not share a transaction. Current pre/post reads expose observed
races; they cannot exclude every change and restoration between reads.

Initial publication leaves `iteration_complete` and `ready` false. The manager
then saves the verified association and original publication receipt in the same
development envelope before automatically continuing through `dk-pr-iter`. The
configured ownership route schedules its actual tasks and finalizers under the
stable `<original-id>/pr-iteration` namespace in the original workflow control.
PR tasks use the existing PR manifest and original development-origin reference;
the pre-PR implementation and alternatives originals stay in their original store.
The original repository manifest owns the consumed run allowances. The PR
manifest binds that owner through its retained development origin; its native
claims reserve against the original manifest before they are saved. Compact
reservation receipts reconcile interruption between those writes without charging
the same attempt twice. Original limits and explicit allowance history remain
binding across restart. No second request or alternatives comparison is created.

Configure the selected route and its tasks/finalizers through the ordinary
`dk-pr-iter` and `dk-pr-fix` settings. Only the applicable original whole-issue
comparison reuses its retained proof. Independently selected PR architecture and
custom comparisons remain required stages in preflight and execution; an
unavailable selected comparison blocks native work. The original development
validation profile, decision gates and current PR/setup evidence remain binding. A missing controller,
failed validation, unresolved human gate, incomplete optional task or unsuccessful
finalizer leaves iteration incomplete and the PR draft. The default plan can
therefore remain blocked by an unavailable later controller; it is never replaced
by a shorter successful plan. Targeted tests remain available; CI mode prohibits
broad local validation. Associated `dk-pr-fix` plans continue through the
[bounded fix controller](fix-cycles.md), including managed repair publication,
selected-mode validation and refreshed current-source review.

CI-mode development now gates each post-draft implementation assignment and
owned source effect on the currently published head. The Go controller joins
check runs and commit statuses with the latest Actions run attempts and jobs,
and reads required checks from classic target-branch protection and active
branch rulesets. A failed check releases a repair only after all observed and
required checks have terminal dispositions. Pending reruns, missing checks,
unavailable evidence and unproven job/attempt associations keep editing blocked.
Partial reruns retain explicitly verified successful jobs from earlier attempts
of the same run and head; current pending jobs still block the entire round.
Cancelled or skipped checks cannot establish successful validation. Local-mode
development uses its resolved local profile without this CI gate; an original
CI constraint remains binding through later settings changes.

The existing observation file retains check obligations, monotonic run attempts,
head history, deadlines and the single allowed extension. Its exclusive observer
lock prevents another edit gate from acquiring observation ownership while the
poller runs. Resume reuses that window and existing task/rerun allowances.
One retained implementation assignment owns each admitted head/attempt round;
another assignment must first observe a later published head or workflow attempt.
Targeted tests remain available through the validation controller while a repair
assignment is blocked. External pushes enter the existing integration boundary
and the new head gets its own observation; historical evidence cannot release
its repair. Workflow and lifecycle reads are finite: GitHub supplies no atomic
head/check/attempt snapshot, so movement after the final read remains a race.
The gate conservatively retains every observed check as an obligation; ambiguous
duplicate job identities and inaccessible branch-policy evidence block progress.
Automatic failure diagnosis, rerun dispatch and publication of later repair
commits remain separate controllers.

Restart after association enters that same iteration directly, reusing verified
native/checkpoint originals and consumed allowances. Interrupted post-draft source
effects reconcile in the PR subject before workspace admission. Push/create
interruption still reconciles the original journal before association, without a
second send or PR. Current lifecycle and permission are observed again; the
historical initial-publication receipt grants no current-head readiness. Actual
terminal child failures are retained before optional-outcome aggregation, and
wrapped or joined errors are inspected for terminal observations. Restoration
cannot release that original authority for later work or resume.

`iteration_complete` requires successful completion of the complete selected
graph, including independent comparisons and optional work. The separate
[readiness boundary](development-readiness.md) requires current-head proof and
original `development.manage_readiness` permission. Without that authority, the
completed iteration leaves the draft blocked at `readiness` with `ready:false`. Ordinary tests
use isolated native Git, simulated APIs and real child-process death at retained
intent/result boundaries; they spend no provider quota or external writes.

GitHub's documented pull-request response requires a body field whose value is
string or null. For an explicitly empty requested body, either empty string or
explicit null satisfies the payload comparison. A missing field, another type,
or null for a nonempty requested body remains uncertain. This handles a legal
response shape; it does not claim that GitHub always normalizes empty input.
The exact string request and original raw native response remain unchanged.
See the [official response schema](https://github.com/github/rest-api-description/blob/fddae8c95c0817701db0f59f0dcfdc90a7a0fab9/descriptions/api.github.com/api.github.com.json).
