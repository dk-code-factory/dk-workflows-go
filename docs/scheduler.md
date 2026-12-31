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

## Process recovery

At startup the daemon takes the exclusive dispatcher lock before recovering
running or interrupted jobs. It invalidates prior claim tokens, preserves
reservations and respects pause and drain. Other jobs can run on independent
targets. A legacy running job with no known workflow ID stays interrupted
because there is no safe way to identify its work.

New jobs reserve their plugin ID before creating any plugin state. The
manager saves the workflow and confirms its queue binding before invoking
the runner. A restarted job rechecks the original policy, checkout, branch,
workflow inputs and admission scope. It uses the existing ID and supplies
no retry or recovery override. Missing admitted workflows and incomplete
preparations with retained history stay interrupted.

Active paid claims and unresolved completion rounds require reconciliation.
The next daemon startup rechecks them. Pending publications can use the
original controller's readback path. Until the original intent is verified
or proven unapplied, the service blocks new native work, source changes and
publication dispatch. Inspect the original task and operation records before
authorizing recovery. Never discard a claim to free a slot.
