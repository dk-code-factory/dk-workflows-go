# Exact completed-result reuse

The task store already supported exact reuse before this experiment. This change makes its use safer: the CLI captures the resolved provider, explicit model, effort and backend/tool contract, and `--fresh` requests a new run. A native default model is deliberately not cacheable because its identity can change without a source or prompt change. Reuse never authorizes editing leaves, bypasses active claims, restores retry allowances or skips the current report validator.

`LeafDefinition.Execution` captures non-secret execution identity. Custom integrations must version its contract when backend, tool or callback behavior outside the request changes. The Go executable is also a captured resource, so implementation changes invalidate earlier results. Omitting the identity, contract or model keeps recording enabled and disables reuse.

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
