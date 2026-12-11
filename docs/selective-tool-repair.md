# Selective-tool repair

The original selective-tool experiment rejected an unreliable implementation.
Its initial explanation was incomplete: it inspected workflow results and handler
logs without tracing the full native sessions. A follow-up investigation found
a concrete interface failure that the handler logs could not show.

`search_file` accepted a configurable context but capped it at 10. Its description
omitted the cap, and Codex's generated TypeScript declaration exposed only
`context?: number`. Models requested larger values. SDK validation rejected those
calls before the workflow's handler logger ran, then returned a generic error.
The agent could not tell which argument to correct.

In the incomplete Codex 1309 session, three searches requested context 14; all
were rejected. This explains the previously unknown search failure. In Claude's
1324 session, five requests used context 20–50. Retrying and falling back to file
reads took 12 model responses versus eight in baseline. Native history contained
27 tool attempts although the handler log counted only 22. The historical CSV's
`tool_calls` column counts handler invocations, not every native attempt.

Claude's separate 1316 failure was different: its tool calls succeeded, but its
final answer included prose before JSON. The strict report parser rejected it.
There is no evidence that selective source tools caused that format violation.

## Repair

[SDK PR 1](https://github.com/dkropachev/universal-ai-sdk/pull/1) returns safe
top-level field/type/numeric-bound validation guidance and emits correlated tool
events before validation. Events exclude arguments, outputs, client IDs and raw
handler errors. Arbitrary handler errors remain redacted. The runner binds this
behavior to SDK revision `f2ecd64d4729`.

The optional `--selective-source` tool now explicitly accepts context 0–100,
including the values requested in the retained sessions, while preserving the
128 KiB response bound. It does not clamp requests silently. Range reads retain
exact source lines, merge overlap and enforce their existing line/byte limits.
The SDK observer persists every MCP attempt and outcome in `tool_attempts.json`,
separately from handler calls. Failure to persist observation cancels the run
and retains its accepted receipts rather than leaving unobservable work running.

The repair keeps reviewer models, semantic prompts, reasoning defaults and the
strict report parser unchanged. It adds no model retries or report extraction
from surrounding prose. The option stays off by default. All driver writes stay
local and no target comments, reviews, pushes or PR updates are authorized.

## Verification method

The repaired source is tested against the exact context values that failed in
the native histories, plus bounds, cancellation, confinement and observation
persistence failures. Full race tests and vet passed, with independent review.

Fresh live runs use the same four pinned Python-driver snapshots and actual
models as the [original study](token-optimization-results.md): `gpt-6.2-sol` and
`claude-sonnet-5-5`. An immutable binary built from source `508ae8a` with SDK
`f2ecd64d4729` has SHA-256
`c9a512439d2af3273c80b331b5aef315673f9f9b31c3dfd874715436c9238e00`.
The root integration has the same source tree, with different cherry-pick commit
identities. Initial screening covers the two incomplete cases and both 1324
regressions; the same binary then runs the other four cases. Earlier attempts
remain intact and retain their costs.

Token totals include input, cache read/write and output. One sample per case
does not isolate the causal contribution of interface changes, cache state or
stochastic model exploration. Handler invocation counts and total SDK attempts
are reported separately. Focused target-project regression checks are independent
of graph completion; neither certifies full driver integration correctness.

## Live results

All eight fresh graphs completed, compared with six in the broken selective
variant and eight in baseline. The repair used 24 distinct native receipts and
3,131,154 processed tokens versus 3,989,114 in baseline, a 21.51% reduction.
Codex decreased 7.91% (2,851,712 to 2,626,057); Claude decreased 55.59%
(1,137,402 to 505,097). These are complete-graph comparisons with all accepted
messages counted, including the local progress and postcheck stages on owned PRs.

| PR | Provider | Baseline tokens | Repaired tokens | Change |
| --- | --- | ---: | ---: | ---: |
| 865 | Codex | 805,169 | 707,875 | −12.08% |
| 865 | Claude | 94,098 | 98,876 | +5.08% |
| 1324 | Codex | 371,685 | 325,733 | −12.36% |
| 1324 | Claude | 154,524 | 116,632 | −24.52% |
| 1316 | Codex | 1,054,169 | 1,000,039 | −5.13% |
| 1316 | Claude | 257,415 | 133,968 | −47.96% |
| 1309 | Codex | 620,689 | 592,410 | −4.56% |
| 1309 | Claude | 631,365 | 155,621 | −75.35% |

The [measurement CSV](selective-tool-repair-measurements.csv) includes token
categories, original broken outcomes, receipt counts, handler invocations,
SDK attempts and artifact hashes. All 386 SDK attempts have paired outcomes:
385 succeeded, zero failed argument validation, and one hit the existing
40-call per-stage handler budget. That rejected 41st call in Codex 1309 was
recorded as a handler error; the graph still completed. No failed work was
replayed. Across the original study and this repair there are 48 attempts,
46 complete, 140 distinct paid receipts and 22,898,995 processed tokens.
The original failures and their costs remain in that ledger.

Native history shows the problematic Claude 1324 searches succeeding, with six
assistant responses versus 12 in the broken variant and eight in baseline.
Claude 1309 batched 36 review calls into one assistant response and used four
focused verifier calls instead of baseline's broader exploration. Its large
reduction therefore cannot be attributed entirely to fixing the context bound.
The small owned Claude case increased 5.08%; the option does not save tokens in
every case. No invoice or subscription-quota reduction is established.

## Target-code quality and decision

The Codex 865 candidate retained the known publication-race finding and fix.
Its exact patch passed 26 focused tests; transplanting its regression test onto
the original head produced one expected failure and 25 passes. Codex 1309 found
a test-only refused-port race: a validation probe that rebinds the released port
reproduced the failed expectation. This does not establish natural flake frequency.
The Claude cases retained their baseline no-finding outcomes, including the
baseline's missed owned-PR defects; completion is not proof of review completeness.

Codex 1316 found and fixed two independently reproduced production problems in
query-plan timeout handling and speculation-generator reentry. Its **exact
generated patch passed 75 tests and failed one new test**. That test assumes
synchronous completion even on an existing control-connection path that defers
expiry through a 10 ms backstop. A separate validation copy explicitly dispatched
that pending backstop: all 76 tests then passed. The same adjusted tests on the
original head produced four regression failures and 72 passes. The raw patch,
its failure and the validation-only adjustment are all retained locally. The raw
generated patch is not fully green and needs a follow-up test correction before
any target publication. No target change was published.

The tool-interface repair passed its unit, race, vet, independent review and
live completion gates in one implementation iteration after the forensic
investigation. Selective source access is accepted as an opt-in feature; the
generated-patch limitation above prevents an unqualified quality-equivalence
claim. The strict parser, review/verification stages and publication guards stay
in force. A final local audit verified distinct persisted receipts, unchanged
saved patches, zero target workflow mutations and zero remaining experiment
runtime processes. Raw native histories and credentials are not published.
