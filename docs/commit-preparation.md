# Commit preparation

After accepted development edits, Go assigns one read-only message/grouping task
and prepares commits itself. The task receives the current owned changes, exact
workspace snapshot, complete relevant existing series and selected rules. Native
completion and its original checklist/receipt are required. A message proposal
cannot stage files, choose a Git command or move a ref.

For an associated PR, preparation uses its observed target and the existing
lifecycle/integration controller. Before a PR exists, a remote repository uses
its current default-branch tip, verified against a local complete-history ref.
An originless request retains its workspace baseline. Current unavailable
metadata, lost write access or target movement blocks affected writes. PR
closure, merge, deletion and external movement retain the existing lifecycle
rules. GitHub metadata and local Git effects are separately observed; they do
not form an atomic cross-service transaction.

Only currently accepted owned postimages enter the prepared tree. Historical
owned path names do not override preserved-foreign receipts. Preparation reads
owned creation, modification, deletion, rename and executable/full ordinary mode
receipts; full filesystem modes remain in ownership evidence even when Git can
represent only the executable bit. A HEAD-derived private index excludes foreign
staging. A separate copy of the original checkout index updates only owned
entries, retaining foreign blobs and flags. Working files, ignored/untracked
files and the source checkout are not cleaned, reset or stashed.

## Inspect the checkout

```sh
dk-workflows commit changes --directory .
dk-workflows commit series --directory . --target origin/main --head HEAD
```

Both commands accept `--checkout` as an alias for `--directory`.
The first command captures status, staged and unstaged patches, untracked
paths and disabled clean filters twice. It rejects conflicts and moving
inputs. It supports an unborn branch. The second command resolves both
revisions locally and lists the commits after their unique merge base in
topological order. Each entry includes author and committer identities,
parents, message and changed paths. Both commands leave the checkout and
index untouched. Missing history and text that cannot be represented
losslessly in UTF-8 require correction before inspection.

## Rules and scope

The existing `dk-commit-split` and `dk-commit-message` scoped configuration readers
retain user, upstream, repository and invocation precedence. Default message line
limits apply to every resulting commit. A supported deterministic policy can be
stored in the existing commit policy's `prompt` as this JSON object:

```json
{
  "max_added_lines": 100,
  "max_files": 5,
  "max_message_line": 80,
  "subject_prefix": "fix: ",
  "required_trailers": ["Signed-off-by"],
  "grouping": "semantic"
}
```

Zero size limits mean no configured size ceiling. `grouping` accepts `semantic`,
`one-per-path` or `single`. The controller checks the entire resulting series,
including inherited commits and each merge parent, rather than only the latest
commit or final diff. Unknown JSON fields, malformed values and contradictory requirements block
preparation. Required trailer keys use canonical `Key: value` syntax.

Semantic plans cover each accepted owned path once for ordinary commits. A
bounded rewrite proposal can instead supply intermediate full-file versions to
split a file into several commits, group existing work or repair messages.
`accepted-owned` names the current accepted uncommitted changes in that proposal;
Go resolves it to a retained physical source commit. The final candidate tree
must equal the intended original-plus-owned tree exactly. Plans cannot expand
into unrelated paths. Each intermediate creation/deletion/rename/mode/content
change participates in the same compound action's path/kind and semantic gates;
final tree equality cannot conceal an intermediate gated change. Ordinary path
groups derive deletion and creation effects from the original per-path changes.
Aggregate rename detection uses a separate copy, so destination add-kind gates
and deletion-kind gates both remain binding when a rename spans two commits.

## Separate rewrite permission

Ordinary implementation, commit, push or merge permission does not authorize a
rewrite. A rewrite needs an original sourced decision policy with the dedicated
ID `history-rewrite`, an explicit instruction to ask before rewriting history,
and a current exact action answer with `permit: true`. Existing `answer_workflow`
records its original statement and source; answering does not resume the workflow.
The stage and commit actions bind the full plan, source identities, physical
observations, configuration and intermediate changes. Changed inputs require a
current answer rather than reinterpreting an old one. Original development
permissions remain binding after PR association.

Every original commit must appear in the source mapping. Splits repeat the
original identity; grouping requires matching author name/email/date and exact
trailer blocks for all combined sources. Distinct authors retain distinct
commits. Native Git trailer interpretation and the original trailer paragraph bytes
(including spacing and folded lines before a Git patch divider) are captured and
rechecked. Message rules separately check canonical final-paragraph trailer keys. Merge rewrites and incompatible author/trailer groupings
remain restrictive outcomes; merge commits can still be assessed and retained
without rewriting their topology. Private object refs preserve original and
candidate series. A separately authorized rewrite does not grant ownership of
unchanged foreign working files. An associated PR retains its exact observed
published head and target in the rewrite plan. Reopening recognizes that unchanged
published head through the accepted replacement receipt, rather than reintegrating
it. A different external push still requires ordinary integration. Publication of
the replacement needs a separate exact lease and remains a later controller.

## Interruption and reuse

Commit intents and observations extend the existing workspace ledger and receipt
chain. They retain compact native-evidence references, configuration fingerprints,
original/candidate object IDs, full snapshots, physical parent identities and
content-addressed index pre/postimages. These records avoid repeated native
analysis and distinguish an applied commit from an interrupted response. They
are not a second workflow store or a settings/transcript snapshot. Admission and
all recovery states share a 32 MiB encoded-record bound, including JSON escaping;
a raw payload that would exceed it is rejected before a workspace pointer is saved.

Each development resume first checks the current implementation assignment,
including requirements and selected alternatives, before reusing a commit plan.
Plans bind the completed implementation generation. Unchanged assignments retain
the original native work and consumed allowances. Changed assignments require
explicit reassessment under the existing refresh permissions and budgets; a new
human design choice does not itself authorize implementation reassessment.
Applied controller commits can supply index/history continuity only through their
exact retained ownership receipt, original native assessment, indices and series.
A wholly unapplied superseded plan can be retired only during explicit
reassessment with its exact physical preimage and original recovery proof.
Its immutable plan and native references remain in bounded workspace history;
foreign locks, changed indices and missing or unknown proof block retirement.

If planning stops after the durable intent pointer or between its two recovery
refs, reopening validates the same native result, accepted preimage, retained
indices, object identities, mapping and rules before installing only missing
private refs with an absent-ref comparison. Existing foreign refs and missing or
unknown proof remain restrictive; recovery does not repeat semantic work.

The controller takes the native index lock and updates the branch with exact old
OID comparison. A private hard link beside the actual Git index retains the
controller lock's inode and prepared bytes; a flock identifies a live writer.
After process death, exact pre/postimage recovery can remove only that matching
owned lock. Foreign, live, replaced or modified locks remain untouched. The XDG
journal can be on a different filesystem from Git's index. Before retry it observes original refs, trees, files, modes and
index identities. An exact preimage is not-applied; an exact postimage can close a
receipt gap. A mixed ref/index state remains uncertain and is never replayed.
Repeated reopening retains original commits, native work, requests and consumed
allowances. Missing, partial, damaged or newer records stay restrictive. No reset
or guessed receipt repairs ambiguity. Cooperative physical-path/index locks and
pre/post comparisons bound races; outside writers that ignore those locks can
still cause an uncertain outcome.

After verified commit preparation, original explicit
[initial publication](initial-publication.md) authority can release the first
push and draft creation. Without that authority, development stops at the
`draft` prerequisite. Once Go verifies and links the draft, it runs the
selected iteration. The separate [readiness controller](development-readiness.md)
requires original opt-in and a complete current-head result.
Later explicit PR actions use the [standalone publisher](pr-publication.md).


## Native policy guidance

A policy can also supply a literal prose prompt or a configured native
provider invocation. The provider runs as a read-only reviewer before
grouping and must return a complete report with a nonempty `policy_prompt`,
findings, no blockers and accepted completion evidence. The grouping task
receives the policy and returns its digest. Recovery checks that digest
against the original provider receipt and the retained commit plan.
Deterministic constraints and separate rewrite permissions still apply.

## Prose candidates

Use `dk-workflows task prose --repository HOST/OWNER/REPO --pr URL --input descriptor.json`
with one ordinary managed descriptor or configured finalizer. Pin the
checkout, target, original base and current head in the definition's Git
inputs. Use complete commit IDs. To resume, replace the input file argument
with `--task-key KEY --head SHA`. The aliases `--descriptor`, `--key` and
`--checkout` correspond to `--input`, `--task-key` and `--directory`.
Supply either a descriptor with its own head or a saved key and current head.
The request records the helper revision and the digest of the bundled prose
contract. Changed rules require fresh candidate selection for all providers.
Reconcile any outstanding claim first.

The command returns a candidate patch and a request for the standard managed
task commands. A pending claim requires recovery. A changed checklist can
require completion checks on the existing analysis. The first pass uses
the original base. An accepted output with unchanged guidance becomes the
next baseline. Equal trees allow reuse. Changed guidance requires a full pass.
The helper never claims a task or edits the branch.

A complete report supplies `changed_locations`, `validation`,
`unresolved_ambiguities` and `reference_verification_limits` arrays.
Include at least one validation result or limitation. Return `prose_cleanup`
with the assigned `baseline` and `head`, plus an existing `output` commit
whose tree matches the current committed tree. Revision 2 requires a no-op
to name the original input head. A pass with edits must report changed
locations and may only modify regular files added or modified in the
candidate diff. Keep file modes unchanged. Existing revision 1 claims
retain their original completion rules during recovery.
Preserve protected examples,
links and identifiers. Report unavailable ASD-STE100 references explicitly.

## Checking message length

```sh
dk-workflows commit check --file ./draft.txt --cwd .
dk-workflows commit check --base origin/main --directory . --max-length 72
```

Choose one UTF-8 file or an exclusive ancestor of HEAD. The branch check
requires complete history and a nonempty range. It reports all violations
with 12-character commit IDs, one-based line numbers and Unicode character
counts. A failure exits nonzero without changing the checkout.

The command reads the effective `dk-commit-message` settings for the checkout,
including `--pr`, `--repository` and `--upstream` context. Pass `--options`
for invocation-local JSON. An explicit positive `--max-length` overrides
`max_line_length` for that invocation.

## Standalone commit policy

Inspect the effective policy with
`dk-workflows commit policy show --repository "$repo"`. The result includes
the selected value, source and file when applicable. Use `--scope user`
or `--scope repo` to inspect only the saved policy in that domain.
The effective view applies user, upstream, then repository settings.
At each level the skill setting replaces the whole saved policy.
Invocation options supplied with `--options FILE` take precedence.
A null override selects built-in behavior and retains its source.
Recapture older advisory specs whose source was recorded as a file path
instead of a scope.

Use these offline commands to pass a policy assignment to a native agent
and check the returned guidance. Store the JSON in a private directory
outside the checkout. Set `repo` to the canonical host/owner/repository
and `pr` to its pull request URL.

```sh
umask 077
dk-workflows commit policy spec --repository "$repo" --pr "$pr" \
  --definition "$private/definition.json" > "$private/spec.json"
dk-workflows commit policy handoff --repository "$repo" --pr "$pr" \
  --spec "$private/spec.json" > "$private/handoff.json"
dk-workflows commit policy verify --repository "$repo" --pr "$pr" \
  --definition "$private/definition.json" --handoff "$private/handoff.json"
```

The definition supplies `skill_identity` (the selected provider or
`dk-workflows:dk-commit-split` for default and literal policies),
`assigned_instructions`, a nonempty `resources` map of labels to paths,
and `governing_inputs_complete: true`. Supply all consumed `instructions`
and `inputs` as path maps and execution `options` as an object. Supply
`git.checkout`, full commit IDs for `git.target`, `git.base` and
`git.head`, with `git.history` and `git.head_sensitive` both true.
Relative paths resolve from `--cwd`, which defaults to the current directory.
Pass the same local split settings with `--options FILE` on spec and verify.
Handoff can reuse the captured settings.

For a provider policy, run the selected provider in the native host after
spec capture. Add `--report FILE` to handoff only in this case. The report
must contain `complete: true`, a findings array, a nonempty `policy_prompt`
and no blockers. Verification rebuilds the assignment from the independent
original definition. A changed input requires fresh capture and assessment.
This checks consistency only. It cannot authenticate a provider report,
authorize Git writes or replace the managed workflow's native receipt.

## Managed prose finalizers

For a selected plain-English or ASD-STE100 pass, the managed controller
records the PR revision and patch digest in `inputs.prose_candidate`.
The native editor and independent verifier receive the scoped patch in
`prose_patch`. An explicit empty file selection produces an empty patch.
A no-op requires the original head, concrete validation evidence and the
reference limitations field. Uncommitted edits cannot satisfy this check.

A managed native editor that modifies prose supplies exact changed file
paths and a null `prose_cleanup.output`. This requests commit preparation.
Only mode-preserving edits of selected candidate files are eligible.
The independent verifier checks the actual edits before the owning fix
cycle can commit them. The normal validation, commit policy and publication
permissions still apply. A completed pass references the resulting commit
and the original verification and push evidence. The direct task interface
continues to require an existing output commit.

After a later fix, the controller reads the last accepted finalizer from
workflow history and verifies both native receipts. An unchanged assignment,
base, target, file selection, setup and reference inputs permit a delta from
the previous output commit. Changed governing inputs require a full pass.
A damaged prior result blocks continuation. Keep reference contents and
availability in the selected inputs so changes invalidate a limited review.

## Drafting a message without staging

```sh
dk-workflows commit draft --directory . --repository "$repo" \
  --ask-file "$private/request.txt" --provider codex
```

Describe the intended scope, original constraints and exclusions in the request.
Use `--options FILE` for local message settings. The command reads the configured
commit template inside the checkout. Supply an external template explicitly
with `--template FILE`. The selected Codex or Claude worker receives both
patches, recent non-merge history, repository guidance and the effective policy.
It can read candidate files, including untracked files. Check that this content
is appropriate for the provider before running. The SDK can keep private logs.

The response includes the proposed message, included scope, exclusions, source
references, policy and original HEAD. A configured policy worker runs separately
with the same read-only access. Drafting grants no Git write permissions and
creates no workflow claim. The result is advisory. Managed cleanup still needs
its own evidence. Changed inputs invalidate the draft. Untracked entries must
be regular files of at most 32 MiB each so their contents can be rechecked.

## Accepting an unchanged series

The managed `dk-commit-split` finalizer assesses the complete published series.
Its local `policy` and `max_passes` options participate in the assignment.
A null policy selects the defaults. The worker receives each commit's patch
against each parent and the complete final patch. For an unchanged series it
must return `outcome: "no_op"`, the supplied `series_digest` and a `coverage`
array in commit order. Each entry contains the full `commit` ID and a
`reason` explaining the boundary and message. The old digest alone is
insufficient. An independent verifier checks the assessment before the
controller returns the original and final pins and an identity mapping.

An unchanged assessment stops after one pass. Required edits block this
finalizer until separately authorized preparation runs. No rewrite, push or
other publication follows from a no-op assessment.

### Reviewing a rewrite proposal

For managed development the initial grouping assessment counts as pass one.
When it proposes a rewrite, the controller uses the effective
`dk-commit-split` limit, from one to five passes including the first. A limit
of one retains the original proposal and its existing approval checks.
Otherwise each additional reviewer receives the proposed groups, original
patches, final diff, policy and original assignment evidence.

An `unchanged` response needs a reason for every proposed boundary. A
`revise` response replaces the entire proposal and requires another pass.
Unresolved concerns or a proposal still changing at the limit block preparation.
The final proposal alone goes to the stage and commit authorization checks.
Recovery validates each retained native response in order against its input
digest, the original assessment and the scoped settings. Existing records
without additional passes retain their original evidence requirements.
Merge topology rewrites remain unsupported and stop before changing history.
