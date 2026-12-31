# Durable scheduling

The service stores scheduling records in `$XDG_STATE_HOME/dk-workflows/v2/service/queue.sqlite`.
The fallback is `~/.local/state` for the state home. Use a private directory
on durable local storage. The database uses SQLite WAL, full synchronization
and foreign keys. Preserve the WAL with the database during offline backup.
The queue links a workflow ID to existing evidence. Task history, approval
records and publication journals stay at their original XDG addresses.

The controller supplies a stable admission key within each repository, a
policy digest, a priority from 0 to 9, prerequisites and verified target
identities. An exact repeat returns the original job even after completion.
A changed request under the same key is rejected. Dependencies name earlier
jobs and must all succeed. A blocked or failed prerequisite keeps its
dependents queued without consuming slots.

Each claim takes one of four global slots by default. Independent processes
use the same retained limit. A claim reserves the PR number within the base
repository and the branch within its source repository when supplied.
Controllers must identify both for work on an existing PR. The owning
transaction ends before the worker runs. Effective priority increases one
level per minute up to 9. Admission order breaks ties.

Queue listings contain scheduling metadata. Only the worker receives the
private input and claim token. A stale claim cannot finish the job again or
replace its workflow. Opening the queue never replays running work.
Interrupted jobs retain ownership of their targets until reconciliation.
