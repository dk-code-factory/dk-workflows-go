# Managed implementation effects

An implementation leaf can apply source changes through `apply_file_effect` after
Go admits its original task claim. Direct managed PR leaves require `--write`.
Development requests require `managed_workspace: true` and verified whole-issue
alternatives before Go assigns the implementation child. Reviewers receive read
tools and cannot obtain this private task capability through input fields.

The broker accepts one exact regular-file effect:

| Kind | Required before-state | Result |
| --- | --- | --- |
| `add` | Absent destination, empty expected hash, zero expected mode | Supplied bytes and ordinary permission mode |
| `modify` | Exact expected hash and mode | Supplied bytes and mode |
| `delete` | Exact expected hash and mode | Absent source; resulting mode is zero |
| `rename` | Exact original endpoint hash/mode and absent destination | Same bytes at destination with selected mode; both endpoints retained in evidence |
| `mode` | Exact expected hash and mode | Same bytes with selected ordinary permission mode |

Every request supplies `path`, `kind`, `expected_sha256`, `expected_mode` and
`mode`. Rename adds `previous_path`; add/modify supply `content`. File payloads
are bounded to 8 MiB. Modes use the existing policy contract's nonzero ordinary
permission bits, at most `0777`; special bits and unsupported resources fail
closed. An empty modification/mode plan is rejected. `read_file` returns the
observed permission mode. Managed `write_file` calls require `expected_mode` and
enter the same broker. Native shell, patch and executable tools remain disabled;
registered validation operations retain their existing capability checks.

Go resolves both logical and physical endpoints against the original source
selection, verifies exact before bytes/modes, and checks the shared decision gate
and original/later authority immediately before effects. Parent creation belongs
to the checked add/rename effect. Newly created parents receive the intended
`0755` mode through their verified open directory descriptors, including under a
restrictive umask. Directories already present when mkdir reports existence are
left unchanged. Descriptor/inode comparisons reject replacements detected between
observations. A replacement before the first inode observation may receive chmod
because mkdir supplies no directory descriptor.
Creation and rename targets use conditional
no-clobber links. Shared physical root and parent locks serialize cooperating
managed and ordinary tools across overlapping roots and aliases. Both rename
parents participate, and path reservations cover parents before creation. All
locks use one deterministic order and canceled waits release partial acquisition.
Endpoint comparisons and complete pre/post source/index observations detect other writers.
These finite observations cannot make comparison plus filesystem replacement
atomic against arbitrary external writers. No rollback, stash, reset or cleanup
of foreign work is attempted. Partial rename endpoints remain available for
reconciliation.

Each native task entry retains `go_source_edits` intent and observation references
in the existing contract-v2 manifest. Their content-addressed immutable artifacts
live beside existing task results, not in a second operation store. Intent binds
the original task/claim/input fingerprint, directory, routes, exact change,
source/index before-state, expected after-state and workspace identities. Direct
nested leaves retain the complete Git-root index/history identity at every
observation without expanding their source-write scope. At most
256 effects belong to an entry, with at most 64 reconciliation observations per
effect. Evidence artifacts are bounded to 32 MiB and contain content hashes,
modes and compact resource records, not file contents or model conversations.

Intent is durable before parent creation or file application. Post-application
observation distinguishes `not-applied`, `applied` and `uncertain`; cancellation,
a missing receipt or a late native error never proves that no effect occurred.
Exact applied effects enter the existing workspace ownership receipt chain.
A crash between ownership acceptance and task-receipt recording is reconciled
idempotently against that same owned snapshot. New owned file snapshots pin full
ordinary modes, including changes such as `0644` to `0600`. Absent optional mode
pins preserve legacy snapshot and receipt identities.

Restart reads pending/uncertain intent before workspace admission in both plugin
and executable routes. It observes the original expected before/after states;
it never reexecutes the edit. Exact before-state records not-applied; exact
after-state records applied. Partial, foreign, route/mode/index/history changes
remain uncertain and block dependent work. Restoring an exact state permits a new
immutable reconciliation observation; older uncertainty evidence stays intact.
Native recovery/retry remains a separate explicit transition using the original
claim and consumed allowances. Read reconciliation uses read-only Git
subprocesses. It starts no paid native/model work and does not replay edits.

After accepted effects, full source-tree and index proof can project only those
verified owned outputs to the original input capture. Original before-state,
reports, native results, task identities and receipts stay unchanged. Unrelated
or later foreign changes fail that proof and cannot become owned through reuse.
An unchanged scoped task can also reuse after disjoint accepted sibling effects.
Go proves a contiguous suffix with both applied task artifacts and the existing
workspace ownership receipt chain, while checking the complete current source,
index and history. Changed consumed paths, routes or modes still invalidate the
task. An active task can advance its next-effect baseline through the same proof;
its original capture, native invocation and consumed allowances stay unchanged.
Current and impending effect paths participate in repository decision and typed
knowledge selection. Owned outputs can change automatic query paths; projection
to the original query identity requires exact source/index proof and unchanged
selected commitments, knowledge, applicability, revisions, sources and proofs in
both original and current scope. Newly applicable evidence blocks affected work.

An explicit retry can reassess changed consumed sources or selected decision and
knowledge evidence after accepted edits. Go first proves complete cumulative
ownership, then uses the existing locked refresh admission with unchanged
governing controls and retained allowances. Ordinary reuse still rejects these
changes. The refreshed generation captures its current baseline; older reports,
native identities and effect artifacts remain immutable and are never replayed.
Missing proof, unresolved claims and foreign changes cannot authorize refresh.

Alternatives retain compact pins for effective phase options and behavior,
original agent controls, setup and the selected decision scope each stage
consumed. Go revalidates those pins before implementation release, capture,
effects and acceptance, including guidance outside the worktree. Changed inputs
reenter existing bounded refresh admission without replacing original designs or
resetting task allowances. Historical alternatives remain separate from current
implementation, CI and publication evidence. This compact retained state avoids
repeating native work and accepted edits after lost responses; fixtures establish recovery behavior,
not measured provider-dollar savings.

Repository semantic selection reuses only validated current immutable native
receipts without reserving a native slot. A required investigation inside an
active SDK invocation cannot wait for that invocation's own capacity. Go retains
one deduplicated exact request and prepared capture, rejects the affected tool,
and admits that independent investigation after the invocation releases its slot.
Changed preparation or cancellation blocks new semantic work; original claims,
receipts and allowances remain authoritative. The editor requires explicit
refresh/recovery and its effects are never automatically replayed. Development
gates and before/after decision and knowledge checks remain current, including
with a nonempty catalog and native concurrency one.

Offline fixtures traverse the actual managed/controller/SDK tool routes for all
five kinds, native semantic proof and exact human permits, startup/repeated
reconciliation, foreign-state preservation and immutable reuse. The managed
development workflow passes accepted effects to
[commit preparation](commit-preparation.md) and
[initial publication](initial-publication.md) under their original authority,
then runs the selected iteration and checks
[readiness](development-readiness.md) when authorized.
