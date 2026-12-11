# Exact completed-result reuse

The task store already supported exact reuse before this experiment. This change makes its use safer: the CLI captures the resolved provider, explicit model, effort and backend/tool contract, and `--fresh` requests a new run. A native default model is deliberately not cacheable because its identity can change without a source or prompt change. Reuse never authorizes editing leaves, bypasses active claims, restores retry allowances or skips the current report validator.

`LeafDefinition.Execution` captures non-secret execution identity. Custom integrations must assert and version a contract that covers **all** external governing inputs, including backend, tools, callbacks, native runtime configuration, presets, profiles and plugins. The CLI requires this explicit assertion with `--reuse-contract VERSION_OR_DIGEST`; its default is empty, so ordinary CLI runs record results without authorizing reuse. The runner cannot infer whether a caller's assertion is correct. Credentials are neither inspected nor retained for this assertion. The Go executable is also a captured resource, so implementation changes invalidate earlier results. Omitting the identity, contract or model disables reuse.

Ignored source files remain accessible to repository read tools but are not captured in the tracked/untracked source manifest. The presence of any ignored entry therefore disables reuse, including ignored directories; their contents are not read into retained state. Introducing ignored files changes the capture guard and cannot reuse an earlier cacheable result. Source capture errors fail rather than authorizing reuse. These conservative guards trade cache availability for complete input coverage; warm avoidance applies only when the caller has pinned all governing inputs.

The optional offline experiment imports historical receipts into explicitly labeled fixture stores. It checks that 16 independent review/verification results survive a cold fixture import and warm reuse with identical normalized reports, original bytes and native receipts. It uses four pinned Python-driver PRs (small/large and owned/incoming), with the same Codex and Claude reviewers as the original evaluation. It never starts a native harness, invokes a model, edits driver source or contacts GitHub.

```sh
DK_REUSE_RECEIPTS=/path/to/retained-evaluation \
DK_REUSE_OUTPUT=/path/to/reuse-measurement.json \
go test -count=1 -run TestRetainedReceiptReplay -v ./internal/workflow
```

Observed original review plus verification usage:

| PR | Codex tokens | Claude tokens |
| --- | ---: | ---: |
| 865 | 344,067 | 43,630 |
| 1324 | 370,713 | 83,671 |
| 1316 | 552,562 | 104,509 |
| 1309 | 499,410 | 566,496 |

Each warm replay made zero worker calls and zero native submissions, consuming zero additional model tokens. These are historical receipt totals (input plus cache read/write plus output), not fresh baseline reruns or newly observed token savings. The experiment shows that valid existing results can avoid a rerun; it does not establish a fresh-review quality or cost improvement. Cache reuse existed previously, so the incremental benefit here is preserving that opportunity while preventing reuse across changed execution settings and honoring explicit fresh requests. Editing and post-edit stages are excluded.

The first replay attempt failed because the test importer expected pure JSON while a retained Claude result used the already-supported exact JSON fence. The second attempt reused the production strict parser and passed all 16 receipts. Original bytes remained untouched. No paid retry occurred.

Unit coverage additionally changes source, feedback, prompt, model, provider, effort and backend/tool contract one at a time; checks implicit-model rejection; verifies explicit fresh retries reserve budgets; checks current validator rejection; and refuses to reuse failed, incomplete or uncertain work.
