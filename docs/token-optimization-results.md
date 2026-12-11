# Token optimization results, 2026-12-11

This is the initial study snapshot. A later [selective-tool repair](selective-tool-repair.md)
traces the native-session failures and records eight fresh complete reruns.
The initial outcomes and costs below remain unchanged.

Five opportunities were implemented in separate agents and isolated branches,
with at most three refinement rounds each. Exact completed-result reuse and
opt-in stage handoffs passed their gates. Evidence preloading, deterministic
no-op stages and selective source tools were rejected in this initial study.

| Opportunity | Rounds | Measurement | Decision |
| --- | ---: | --- | --- |
| Evidence preloading | 3 | First bundle: 7.59% fewer tokens but missed a known baseline defect. Verifier bundle: Claude tokens increased 0.39%. Compact bundle: combined tokens increased 10.63%. | Reject |
| Stage handoffs | 3 | Same frozen reviewers; downstream tokens decreased 10.38%, or 6.08% including identical original review costs, across the two affected owned PRs. | Merge, opt-in |
| Exact completed-result reuse | 2 | Sixteen historical read-only results replayed identically; warm reuse made zero new worker/native calls. | Merge safety hardening |
| Deterministic no-op stages | 1 | No eligible stages in eight baseline cases; zero tokens avoided. | Reject |
| Selective source tools | 3 | Six of eight workflows completed; four of those six used more tokens. Failed attempts consumed 540,310 tokens. | Reject |

The results describe this bounded experiment, not full upstream workflow parity.
Default fix/review plans still reject missing controllers at preflight. See
[experiment operation](pr-experiment.md) and [reuse contracts](token-reuse.md).

## Method and accounting

The fresh baseline and transport candidates used four immutable snapshots of
`scylladb/python-driver`, representing both PR sizes and ownership routes:

| PR | Route | Changes | Pinned head |
| --- | --- | --- | --- |
| [865](https://github.com/scylladb/python-driver/pull/865) | Small, owned: local progress | +60/-17, 2 files | `e26c4b13c6d0afbfc7e994176656c6f67c833b68` |
| [1324](https://github.com/scylladb/python-driver/pull/1324) | Small, incoming: review | +69/-2, 3 files | `1e2d02164a4154ce3cd1de5e07193fba0cb0b1b4` |
| [1316](https://github.com/scylladb/python-driver/pull/1316) | Larger, owned: local progress | +598/-11, 3 files | `1085eecd1008a77423ac46d311aca6df34d92dd8` |
| [1309](https://github.com/scylladb/python-driver/pull/1309) | Larger, incoming: review | +1513/-304, 14 files | `8e74f7536d812d03b61517efd0e6d8ab8717da22` |

Official native runtimes were Codex 0.172.0 and Claude Code 2.1.337, using existing
subscription credentials. Actual receipt model IDs were `gpt-6.2-sol` and
`claude-sonnet-5-5`. Semantic reviewer instructions, independent verification,
native reasoning defaults and permissions stayed fixed. Candidates changed only
the specified delivery, dependency, reuse or source-tool behavior. All fresh
baseline and evidence/tool candidates used paged evidence; earlier agent-managed
comparisons used a different small-case transport and are a separate study.

There were 40 fresh workflow attempts, 38 complete and two incomplete, with 116
distinct persisted native receipts and 19,767,841 processed tokens. Failed work
is included. Every token category was reported: input, cache read, cache write
and output; output already includes reasoning. The sanitized
[measurements CSV](token-optimization-measurements.csv) retains every attempt,
actual model, token categories, message/tool counts and result SHA-256. Its
`tool_calls` column counts handler invocations; pre-handler validation rejections
were absent and were subsequently recovered from native histories. Raw
reports, patches and native logs remain local; they are not published here.

These totals exclude the historical reuse fixtures and the agents implementing
the experiment. A handoff candidate's CSV row includes only its two newly accepted
downstream messages. Its imported review receipts are referenced separately in
the local artifacts and never charged twice. Whole-graph comparisons below add
the same original cold prefix cost to both arms.

One sample per cell; cache state, order and stochastic downstream behavior were
uncontrolled. A token reduction alone does not establish equal quality. Cached
tokens count toward processed totals but have different valuation from uncached
input. Subscription charges are unknown; neither dollar nor subscription-quota
savings are established. Do not add gains across opportunities without testing
their interaction.

## Handoffs: accepted with conservative guards

Verification retains the original review. Progress can omit that review only
when the complete verifier report explicitly accounts for every candidate and
repeats every confirmed finding's details. Postcheck then receives complete
verifier and progress reports. Unknown fields, incomplete mappings and malformed
or phantom dispositions preserve full history. Original reports remain durable.
The option defaults to false; applications without a dependency selector keep
the existing engine behavior.

The controlled candidate imported the exact successful read-only review and
verification prefix from its cold baseline. Both arms used the same compiled
executable and explicit model. Captured generated request/native contracts bind
the prompt, tools, instructions, configuration, billing and approval policy.
Older or changed contracts are rejected before native work. Only the absolute
checkout directory is normalized to its pinned head.

| PR | Cold prefix | Baseline downstream | Candidate downstream | Downstream reduction | Baseline whole graph | Candidate with same prefix | Whole-graph reduction |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 865 | 312,984 | 454,895 | 397,986 | 12.51% | 767,879 | 710,970 | 7.41% |
| 1316 | 481,269 | 668,964 | 609,239 | 8.93% | 1,150,233 | 1,090,508 | 5.19% |
| Combined | 794,253 | 1,123,859 | 1,007,225 | 10.38% | 1,918,112 | 1,801,478 | 6.08% |

All four live graphs completed. Prefix reports, evidence and four captured
contracts matched; new receipts were distinct. Incoming and initial reviewer
payloads remain unchanged apart from fresh receipt IDs, checked by fixtures.
Captured Claude owner reports failed the conservative elision guard, so no
Claude handoff gain is claimed and unchanged cases were not rerun at cost.
On 865, uncached downstream input increased from 37,948 to 57,418 while cached
input fell from 414,848 to 338,688. The lower processed total must not be presented
as a lower bill or quota debit.

Independent project checks ran in separate validation checkouts with credentials
and external networking unavailable. The Python target's own pytest tests were
launched by an isolated Go validator; no Python or JavaScript workflow helper
was used. For 865, both patches passed 26 existing/generated tests and 27 with
the fixed independent race probe. For 1316, baseline/candidate passed 75/74 tests
and 77/76 with fixed independent planning/speculation probes. These focused
checks are not full driver integration certification.

Validation adaptations and their original failures were retained: shifted hunks
required exact probe-body transplantation; a generated test name collision needed
a unique name; a changed private timer signature required the same forwarding
wrapper in both arms. Measured checkouts and patches remained untouched. A test
wrapper TypeError was not classified as a driver defect.

Measured handoff source: `e32fd79`; executable SHA-256:
`d626240ca846f4e214797b1897a553d7a129aad57cb6375a3572a9e1dc2af01d`.
Subsequent integration adds strict exact-JSON-fence import compatibility and its
regression test; the measured reports were plain JSON and binaries stayed frozen.

## Other opportunities

Evidence preloading removed mandatory evidence tool rounds while delivering the
same source bytes. Round one used 3,686,224 tokens versus the 3,989,114 baseline,
but missed the known 1316 speculation defect. Its alternative documentation fix
was incomplete. Round two screened Claude only: 1,141,823 versus 1,137,402 tokens;
it did not pass the token gate. Round three restored the known owned-PR defects
and passed their focused tests, but cost 4,413,279 tokens overall. Smaller payloads
did not ensure smaller native token usage. None of these variants was merged.

Reuse replay imported 16 historical review/verification receipts costing
2,565,058 original tokens. Warm reuse preserved reports, original bytes and
receipts with zero new calls. This was an offline replay, not a fresh live
efficiency test. Reuse already existed; the merged change requires explicit
execution/model/contracts, invalidates changed governing inputs and supports
`--fresh`. Ignored tool-visible files disable reuse without retaining contents.

Strict no-op prerequisites matched none of the eight fresh baseline cases.
Confirmed fixes required downstream work; ambiguous synthetic verifier statuses
could not authorize skipping it. No paid candidate runs were needed to establish
zero eligible skips, and the optimization stayed unmerged.

Selective source tools reduced replayed tool JSON by 992 bytes (6.42%) after
three fixture refinements. Live results were worse: only six of eight completed,
versus eight baseline completions. The completed matched subset used 3,071,754
tokens versus 3,111,010 (1.26% lower), but four cases regressed. Total candidate
expenditure was 3,612,064, including 540,310 on failures; comparing that partial
total against a complete baseline would be misleading. One failure had prose
before strict JSON; another reported a source-search failure whose precise cause
was not established at the time. The subsequent [forensic investigation](selective-tool-repair.md)
identified undocumented argument bounds and generic validation feedback.
Failures were retained without parser relaxation or paid
retries. Both completed owned Codex patches passed independent regression checks.

Full Go race tests, vet and independent review are required for accepted code;
GitHub CI must pass before merge. Scylla targets received zero workflow writes:
no comments, reviews, commits, pushes or PR updates. All driver fixes remain local.
