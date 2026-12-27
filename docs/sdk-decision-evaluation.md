# Guarded decision proposals

Keep the Go catalog authoritative. SDK v0.2.0 can deduplicate proposals,
reject stale record revisions and present an exact conflict for host review.
The experiment found a mismatch at resolution. An SDK override can publish
a changed subject while Go still requires both an authoritative scope revision
and a matching independent assessment. Using SDK publication as confirmation
would bypass those checks.

Run the offline comparison with

```sh
go test -race ./internal/decisions -run 'SDKDecision|Supersession|VerifyAndReconcile'
```

The fixture starts from a confirmed decision with a captured maintainer quote
and a simulated independent execution receipt. A memory-only dataset stores
subject digests and assessment IDs. A producer-only ID is rejected. A verified
reference publishes. A stale write fails before review. Changing scope and
supersession changes the subject and produces a conflict tied to record revision
one. Even after the SDK publishes the override, Go refuses the revision first
for missing authority, then for reusing the previous assessment. The complete
catalog digest, including coverage, stays unchanged. Companion tests exercise
sourced replacement on descendant branches, cycles, reconciliation and retained
unresolved questions.

This guard checks a fixed catalog snapshot. It does not authenticate a verifier
or refresh proofs. Production adoption would need the existing source, conflict,
coverage and supersession checks plus reconciliation between two journals.
No reduction in verification work was demonstrated. Keep this experiment
test-only and preserve the single Go write path.
