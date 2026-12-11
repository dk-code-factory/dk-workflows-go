# Local PR experiments

`go run ./cmd/pr-experiment` compares bounded Go-managed PR workflows with an
agent scheduling the same leaf stages. It is an opt-in live experiment, uses
subscription quota, and does not establish full upstream workflow parity.
The shipped default fix/review plans still fail preflight where controllers
are missing. The experiment overrides tasks/finalizers explicitly.

The stages are review and independent verification, followed by local progress
and a static post-check for an owned PR. Ownership uses the numeric authenticated
GitHub account ID. The agent baseline can call only an at-most-once stage tool;
the host checks order and completion. Both modes use the same SDKWorker and
leaf instructions, fresh detached checkouts, pinned snapshots, and native model
defaults. Native result receipts retain the actual model IDs and accounting.

Prepare an artifact directory outside your working repository. Populate its
`source.git` bare cache with the PR heads as `refs/heads/eval-N` and their base
commits using `git fetch` from the public repository. Disable hooks and set any
remote push URL to `disabled://no-publishing`. Then collect each snapshot:

```sh
go run ./cmd/pr-experiment --root /absolute/artifacts --repo scylladb/python-driver --pr 1324 --prepare
```

Snapshot collection permits only GitHub GETs and GraphQL queries. It retains
all paginated feedback, thread resolution, exact head/base/target commits and
the merge-base diff, and rejects a moving target during collection. Repeated
snapshot collection cannot overwrite an existing snapshot.

Use an explicitly prepared and authenticated private native SDK runtime:

```sh
go run ./cmd/pr-experiment --root /absolute/artifacts --pr 1324 --provider codex --mode go --runtime /absolute/native-runtime
go run ./cmd/pr-experiment --root /absolute/artifacts --pr 1324 --provider codex --mode agent --runtime /absolute/native-runtime
```

Use `--provider claude` for the Claude pair. Native approvals are denied and
executable tools are disabled. Models receive source-reading tools and bounded
evidence pages. Only the progress stage of an owned PR gets a local editing tool,
restricted to existing PR-changed files. No model gets a GitHub API or publication
tool. No workflow Python/JavaScript helpers are executed.

Paged evidence is the CLI default. The review completion gate requires every
metadata, diff and feedback page to have been fetched. Feedback projection keeps
all bodies while removing REST inline bodies already present in review threads;
the full original responses remain in the snapshot. The legacy nonpaged protocol
is retained behind `--paged=false` solely to reproduce earlier experiments.
It is unsuitable for large evidence: native harness output limits can prevent
workers from seeing the complete diff or feedback.

Each run has an exclusive `started` marker. Failed or interrupted paid work is
retained and cannot be replayed in the same run identity. Receipts are written
after each native message, including failed work. Outcomes, tool calls, coverage,
wall time, local patches and `git diff --check` results stay under `runs/`.

A completed graph proves stage execution, **not patch correctness**. Validate
patches separately with the target project's tests, and keep failing tests in
the comparison. Do not count a documented compatibility decision as an
unambiguous implementation defect. Native tokenizers, cache state and stochastic
leaf behavior differ: compare modes within a provider and PR, and show coordinator
usage separately. Token valuations are not subscription invoices.

The optional `--handoffs` candidate changes only predecessor delivery in this
bounded experiment. It keeps the full review for verification, then supplies the
full verifier report to progress and the full verifier and progress reports to
postcheck. The original review is omitted from those last two requests only when
the verifier explicitly accounts for every candidate and repeats the complete
details of every confirmed finding. Missing dispositions, unknown review fields,
partial reports, or incomplete confirmed findings retain the full history. All
original stage reports remain in `stages.json` and `result.json`.

The option defaults to false. Custom workflow tasks retain the engine's existing
delivery of every prior report unless an application explicitly supplies an
`Engine.Dependencies` selector. Selectors can run concurrently for sibling tasks
and must not mutate prior outcomes. A selector error prevents that leaf submission
and follows the task's existing required/optional failure rules.

Candidate cells have a `-handoffs` suffix and include `handoffs.json`, with the
kept predecessor IDs and canonical before/after byte counts and SHA-256 hashes
for each stage. Byte reductions are a diagnostic, not a token-saving claim. Use
fresh native receipts from matched runs to compare tokens and retain all failed
attempts. This option leaves incoming review and the initial independent review
and verification requests unchanged, apart from the native receipt IDs that differ
between all fresh runs.

For a controlled comparison of downstream handoffs, `--prefix` imports the
review and verification outcomes from a complete, unoptimized local baseline:

```sh
go run ./cmd/pr-experiment --root /absolute/downstream --pr 865 --provider codex --mode go --runtime /absolute/native-runtime --prefix /absolute/baseline/runs/865-codex-go-paged/result.json
go run ./cmd/pr-experiment --root /absolute/downstream --pr 865 --provider codex --mode go --runtime /absolute/native-runtime --prefix /absolute/baseline/runs/865-codex-go-paged/result.json --handoffs
```

Populate the downstream root with the exact same immutable snapshots and source
objects first. This local fixture mode accepts only owned PRs with paged evidence
and Go scheduling. Produce the baseline with an explicit `--model` and use the
same compiled experiment executable in both arms. Each actual leaf submission
records a fingerprint of its complete generated request, prompt, instructions,
native configuration, tool schemas, billing and approval policy, and executable
SHA-256. Only the absolute checkout directory is normalized to the pinned head.
An imported prefix must match those originally captured fingerprints before its
reports can be reused. Older baselines without these contracts are rejected.
It also checks the snapshot digest, complete identical snapshot and
head, original successful native receipts, actual model, unchanged report bodies,
read-only prefix tools and original coverage. It pins fresh downstream work to
the imported actual model and fails if a new receipt reports a different model.
Review and verification are marked reused. Their original receipts are referenced
under `imported_prefix`; `receipts` contains only newly accepted progress and
postcheck work. Imported charges are zero, and the original artifacts are left
intact. Cells append `-prefix` to their identity. This is an explicit experiment
fixture import, not automatic runtime conversation recovery or a fresh review.
Keep the original prefix's cold usage in the experiment report. When presenting
whole-graph estimates, add that same original prefix usage to both downstream
arms; do not count the explicit fixture import as a handoff saving.

`--selective-source` is an opt-in source transport experiment. It keeps the same
reviewer assignments and the existing `read_file` tool. `search_file` returns
every selected match while omitting context lines already returned for an earlier
match in that response. Match lines and context line numbers remain one-based;
more than 30 hits get explicit `truncated`/`next_match_offset` pagination.
The optional `context` accepts 0 through 100 lines (default2), `match_limit`
accepts 1 through 30 hits (default30), and `match_offset` is nonnegative
(default0). These bounds appear in the description as well as the input schema;
some native tool displays omit numeric schema constraints. Requests are never
silently clamped. `read_ranges` can retrieve up to 16
exact ranges from one source file in one call. It merges overlapping or adjacent
ranges and rejects requests beyond 1000 unique lines or 128 KiB. Search responses
also reject output beyond 128 KiB rather than silently truncating source text.
Baseline and selective runs have distinct immutable run identities.

Replay actual recorded searches without making provider calls:

```sh
SOURCE_TRACE_ROOT=/absolute/artifacts SOURCE_TRACE_REPORT=/absolute/replay.json go test ./internal/experiment -run TestSelectiveTraceReplay -v -count=1
```

The replay checks all legacy match/context lines against the pinned source head
and reports serialized output bytes. Those are transport measurements, not token
counts; only live native receipts measure token usage.

`tool_attempts.json` separately journals SDK `tool.call` and `tool.result`
metadata, including schema-rejected attempts that never enter a handler. It
records the stage, host-generated call ID, registered tool name and status.
Safe schema-validation feedback may be retained; arguments, outputs and
arbitrary handler errors are excluded. `tools.json` continues to count handler
invocations, so it must not be described as the total number of tool attempts.
Missing diagnostic metadata or a failed journal write cancels the workflow and
retains accepted-message receipts. This observer requires the SDK tool-diagnostics
binding; the runner fails explicitly when an older backend emits metadata-free
tool events.
