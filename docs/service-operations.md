# Offline operations

## Before maintenance

Record binary revision and checksum, provider runtime and images, capacity,
policy revision, installation identity, active job IDs and the current
`service report`. Run `dk-workflows service drain` and check
`dk-workflows service status` until drained. Stop the systemd unit and any
interactive clients, SDK children and timers. Prevent automatic restart.
Use a dedicated account and the same HOME and XDG settings as the unit.
A daemon lock check alone cannot exclude interactive writers.

## Backup and restore drill

Pre-create a private parent outside Git checkouts on encrypted storage.
Use a new absolute destination each time. Run as the service account.

```sh
umask 077
dk-workflows service backup --destination /srv/private/pre-upgrade
dk-workflows service restore --backup /srv/private/pre-upgrade \
  --digest "$TRUSTED_DIGEST" --destination /srv/private/drill-home
```

Keep the digest from the first command in the independent operator log.
Store the backup read-only. The second command verifies it before creating
a fresh staging home. Never use partial output after an error. Quarantine
failed copies. There is no overwrite or in-place restore.

The snapshot covers the workflow state and configuration, SQLite and its
sidecars, operations, CI evidence, repository policies and legacy runs
including prompts. Only directories and regular files are supported.
Copies are private and preserve owner execution. Back up checkouts including
Git administrative directories, worktrees, operator policy, service unit,
SDK configuration and installation secrets separately under appropriate
access controls. For symlinks or special files use an offline filesystem
snapshot of the whole installation. Never follow a link to copy credentials.

Restore prints the original absolute roots. The staging home uses the default
XDG layout. On an isolated machine with writes to GitHub and providers
disabled, map those trees and checkouts back to their original paths before
running the daemon. Preserve directory ownership, private modes and original
paths in receipts. Check SQLite integrity, queue IDs, admission keys, claim
ownership, stop state and outstanding publication operations. Reconcile
remote effects after the backup point before reconnecting. A backup alone
cannot prove that a later send never happened. Keep dispatch disabled if
any action remains uncertain. Prevent concurrent ownership by the old host.

## Upgrade and rollback

Run the drill with the candidate binary first. Opening the queue migrates
supported schemas transactionally through version 10. Use the recorded
capacity. A newer unknown schema or changed limit stops startup. Verify
health and compare the report and retained evidence before resuming.
Run the regression drill with
`go test -race ./internal/scheduler -run '^TestOffline'`.
For rollback stop all writers and preserve the new state separately.
Restore a matched pre-upgrade binary and snapshot, then reconcile later
operations and accepted work. Never downgrade the live database in place.

## Retention and measurement

Retain original task, native response, approval, policy, journal, cost,
installation, provider and release evidence for the full audit and recovery
period. Keep at least one verified independent restore point spanning every
upgrade. Apply operator retention limits only to redundant copies after a
successful drill and after checking outstanding claims, holds and evidence
references. No automated deletion runs. Retire disposable build containers
and regenerate derived caches separately. Preserve the original even if a
recovery attempt fails.

`service report`, MCP and the private metrics endpoint include nearest-rank
p50, p90, p95 and p99 by repository. The JSON total uses individual jobs
across repositories. Durations start at first claim and include recovery
time through terminal disposition. Reported, estimated and charged USD
remain separate. Each job contributes its latest observed amount when the
corresponding receipt count is positive. Missing costs are excluded. Check
sample counts and unavailable usage before setting budgets.
