# SDK v0.2.0 follow-up experiments

Keep [selected knowledge delivery](knowledge-cache-pilot.md) opt-in. Retain
Go scheduling, task recovery and authoritative evidence. See also the
[guarded decision comparison](sdk-decision-evaluation.md).

## Review evidence

The SDK JSON contract round-trips a typed reference for each finding. Go binds
its ID and content digest to a source revision and digests of both simulated
native receipts. A well-formed row can still cite a different finding, change
a disposition or repeat a valid row. The host checks the original verification
report, recovers reasons and source references from it by ID and runs
verifyFixReport on the projection to enforce exact coverage. Only confirmed
originals proceed. Keep native reports immutable and recheck live source in
verifyFixFindings. The experiment simulates that revision check with two
fixed inputs. Adding a second stored representation would duplicate validation.

## Read-only stages and alternatives

An offline backend runs the compiled collab graph. One review stays in flight
until the other review's verification and draft have committed. A group
barrier would block verification on the held review. Each edge passes its
predecessor's text. This permits early drafting of an independent finding.
A consolidated draft still needs every relevant review and verification.
The fixture has no publication path and measures ordering only.

Two independent root assignments receive the same validated rubric and
overlap. Go binds each returned option to its assigned ID, computes scores,
rejects a fabricated total and selects the 90-point alternative over the
60-point smallest change under a 10-point minimum gap.

Allowing simultaneous replies during development produced a stale SDK work
status decision and stalled completion. The fixture orders replies using
committed status receipts and fails on any status error. Production use
would need reconciliation of stale decisions without repeating native work,
plus proof of equivalent retry, cancellation and recovery behavior. Keep
current barriers until those properties and a runtime benefit are demonstrated.

## Derived cache lifetime

On Linux amd64, Go 1.27.5, Intel i7-13700H, three batches of five open/close
operations with one record and a 1 KiB summary gave these means in ms/op.

| Store | Batch 1 | Batch 2 | Batch 3 | Median |
| --- | ---: | ---: | ---: | ---: |
| Empty | 239 | 310 | 262 | 262 |
| Reopened | 137 | 112 | 94 | 112 |

Each rebuild uses a fresh directory. Reopens verify reuse of the snapshot ID
after closing the previous handle. Directory allocation is excluded. These
local timings include SDK file handling and exclude model work. They support
reuse for repeated projections. They cannot establish an optimal TTL.

Keep the current 16 MiB retention budget, latest snapshot per projection,
seven-day idle policy and LRU eviction. Honor live reader pins (one-minute
lease renewed every 20 seconds) and captured source references. Reject
growth if no eligible space remains. Avoid archiving derived snapshots.
Archive original evidence and selection metadata under existing repository
policy. A lease cannot protect a suspended session indefinitely. On resume,
revalidate authoritative inputs and reopen the exact projection or rebuild
from those inputs if absent. Missing or changed proof requires refresh.
The recovery test closes all handles before reopening and also reconstructs
the same evidence in an empty store. It does not simulate process crashes.

## Reproduce offline

```sh
go test -race ./internal/workflow -run 'TestSDK(FindingProjection|ReviewStages|RubricBranches)'
go test -race ./internal/knowledgecache -run 'Test(DerivedCacheRecovery|CacheReusesBuildAndRetainsPinnedScope)'
go test ./internal/knowledgecache -run '^$' -bench DerivedCache -benchtime=5x -count=3
```
