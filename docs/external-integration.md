# External changes in managed PR workspaces

The Go controller observes the linked open PR at editing, CI waiting, publication
and readiness boundaries. It checks the current head, target branch tip,
repository/ref identity and write permission, fetches the observed branches into
private refs, then observes them again. The original accepted request supplies
policy and task authority. A lifecycle observation grants no permission.

Compatible updates integrate automatically. An ancestor fast-forwards; compatible
divergence produces a merge commit with the original commits as parents. Commit
objects, foreign authors, trailers and reachable ancestry remain intact. The
controller uses `merge-tree`, `commit-tree` and a private index to calculate the
committed tree separately from owned staged and working overlays. Uncommitted
owned bytes never enter the integration commit. No reset, rebase, stash, clean or
history replacement runs. Configured external merge drivers remain unsupported and are
rejected before a driver command can execute.

Foreign staged, unstaged and untracked work can remain when disjoint from the
integration. Its exact bytes, ordinary modes and index entries are preserved and
recorded in the ownership receipt chain as foreign. That retained exclusion takes
precedence over historical owned-path names during subsequent integration plans,
conflict proposal admission and apply, as well as managed source edits. Advancing
the observed workspace does not adopt those foreign bytes. Overlapping foreign or
unknown state blocks affected work, including after recovery. Symlink and unsupported resource changes
remain restrictive; unrelated existing symlinks can be preserved. Parent routes,
original directory identities, file preimages and modes are checked under the
existing physical source locks. File replacement is atomic; creation uses a
conditional link. Existing directory modes remain untouched; new parents use
`0755`. Observations and cooperating locks cannot exclude arbitrary outside
writers between filesystem operations.

Ordinary tracked file/directory replacements also integrate: `a` can become
`a/nested/b`, and the reverse can replace that tracked subtree with `a`.
Deletions run before creations. The retained intent includes original directory
identities, ordinary modes and exact child inventories. A directory can be
removed only when every leaf is an exact planned deletion and it is empty at
removal; unrelated empty directories, ignored/untracked children and aliases
block the transition. Created and removed parent observations are retained before
later effects. Recovery checks final parent identities and modes as well as the
files, index and ref. Partial topology effects remain uncertain and cannot replay.
Original and final snapshots each retain their own full-mode pins, including
endpoints deleted by the topology change. Existing plan formats remain readable.

Changed consumed source, PR evidence, decisions, setup and knowledge invalidate
only affected assignments and dependents. Explicit source-local tasks with no
moving PR inputs can reuse unchanged original work. An active SDK editor can
advance its transient source baseline only through a complete applied integration
receipt chain disjoint from its original selection, with exact current tree and
index proof. Inner source-effect checks observe current remote ancestry without
recursively acquiring the edit locks. New movement is reconciled after releasing
those locks. A proven not-applied effect can continue under the same original
authority; an accepted effect is retained once and is never sent again.
Unknown selections, missing receipts, overlapping changes and other
task generations cannot establish that continuation. Original task captures,
native results, claims and consumed allowances remain unchanged.

A conflict creates one bounded read-only semantic assignment per original path
and merge phase: committed head, target, owned working overlay or owned index.
Its stable identity includes the original integration and path; its input retains
original base/ours/theirs object identities, exact base64 bytes, modes, source
commits and current remote evidence. Each phase admits at most 32 conflict paths
and 8 MiB per endpoint. Immutable references retain all consumed phase repairs,
including different outputs for the same path in working and staged content. Accepted resolution output is bounded to 8 MiB per path
and 16 MiB across the consumed phase outputs for one integration. Models return content, deletion and ordinary mode proposals;
they receive no Git or publication tools. Missing required setup/decision proof
blocks admission. An active editor releases its native reservation before deferred
conflict investigation; it must refresh before further affected edits.

Apply, stage and commit gates are prepared before the first file effect and
rechecked during the transaction. Each action describes its own transition:
working bytes/modes, index blobs/modes or committed tree. Equal working bytes
therefore cannot erase an index or commit permission obligation. Relevant semantic gates use separate attributed
SDK assessments under existing task and allowance controls. An applicable result
still requires the original human permit; unknown applicability stays blocked.
Original development authority, exact source observations, native receipts and
current governing evidence remain binding at every phase. A private transient
controller capability recognizes only the original preimage or already authorized
postimage; observed dirty bytes cannot recreate it after interruption. Pending
conflicts pause affected work and dependents while proven disjoint siblings remain
eligible. Whole-workflow stops remain global.

Each integration intent lives in the existing private workspace ledger. It pins
original ownership/receipt references, before/after files and index, commit/tree,
parents, source evidence and repair references. Private Git refs retain required
objects across garbage collection. Recovery reads files, index, refs and parent
evidence before another attempt. Exact before-state establishes not-applied;
complete after-state can close a lost ownership/receipt response. An exact
no-effect supersession has its own decodable disposition: it retains incomplete
conflict originals and accepted stale proposals while admitting fresh attributable
work for new remote evidence. Partial, foreign
or unproven state remains uncertain and is never replayed. Historical applied
integrations remain history when subsequent owned work is accepted.

Publication of a required integration merge uses the existing publication journal,
the owning request's push permission and exact push gate. An existing-ref push
uses `--force-with-lease=<ref>:<retained expected OID>` together with an independent
check that the proposed commit descends from that exact OID. The lease is a
conditional ref update, not permission to replace history or create a branch.
Deletion or movement observed by Git during negotiation rejects the send. Current
PR and permission reads still run before and after.
Its bounded native execution receipt retains argv, PID, exit, output prefixes,
complete-stream counts and hashes, including when the response is uncertain.
Recovery observes the exact remote commit or proves it is an ancestor of a newer
remote head before another attempt. It never resends an unresolved push. A separate
no-effect outcome requires the original versioned native receipt: the exact
single-ref lease command, terminal exit, complete byte-validated streams and the
specific porcelain stale-lease rejection. Current lifecycle, permission and fetched
ref observations remain mandatory. Generic errors, partial or unknown receipts
and lost controller replies stay uncertain. A proven rejection is retained as
`not_applied` with its original intent and native response sealed; it cannot be
sent again. Compatible current heads then use ordinary three-way planning and a
fresh authorized conditional publication, including compatible divergence. Missing
retained no-effect proof blocks later preparation. This adds no internal retry loop
and does not renew task identity, native work or consumed allowances. A later
head still requires fresh integration and head-bound CI/readiness proof. An
unpublished local merge cannot pass CI for the older remote head. GitHub APIs and
Git transport do not share an atomic transaction. The conditional Git update
protects the observed old ref; GitHub lifecycle and permission observations have
separate observation windows. Detected mismatches require reobservation. These
checks cannot detect every intervening change that returns to the same state
(an ABA change), or make permissions and the Git ref update atomic.

Closed/merged PRs, deleted head repositories/branches, permission loss, unavailable
APIs/checks and unresolved effects stop dependent work. Reopening or replacing a
PR needs a new authorized action. The integration boundary handles compatible
source effects. [Initial publication](initial-publication.md) and
[authorized PR publication](pr-publication.md) own their distinct actions.
Offline tests use real temporary Git repos
and remotes plus simulated GitHub and SDK providers; they spend no provider quota
and do not write to live external services.
