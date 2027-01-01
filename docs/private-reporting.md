# Private task reports

Run these commands in the checkout. Use the same repository, PR and run
as the original task. Omit `--pr` for a repository assignment. Keep output
in private storage. Paths and task identities may be sensitive.

```sh
dk-workflows task next-actions --repository github.com/o/r --pr https://github.com/o/r/pull/7 --input inspection.json --after 0 --limit 20
dk-workflows task spending --repository github.com/o/r --pr https://github.com/o/r/pull/7 --run review-7
dk-workflows task progress --repository github.com/o/r --pr https://github.com/o/r/pull/7 --run review-7 --after 0 --limit 20
```

## Inspect the next action

An example `inspection.json` for configured reviewers follows.

```json
{
  "skill": "dk-workflows:dk-pr-reviewers-run",
  "run": "review-7",
  "cycle": "first"
}
```

Use the original `options`, `upstream` and reviewer `workflow` when applicable.
For Git-bound assignments include current full `git.head`, `git.target`
and any applicable `git.base` commit IDs. The controller reads current
configuration and retained definitions. Supply `definitions` keyed by
location such as `reviewers/0`, `tasks/1` or `finalizers/0` when a definition
is missing or ambiguous. Use the definition object from
[task preparation](task-checklists.md).

Locations count from zero across each selection. Members of a parallel
group can proceed together. Later groups depend on prior groups.
Optional maps add checks for individual locations.

- `dependencies` lists additional locations or retained `key:KEY` prerequisites.
  Explicit references require a reusable result.
- `applicability` selects a retained `key` and JSON `pointer` in its normalized
  report. Skipping needs a matching invocation, a boolean decision, a
  reason and evidence references.
- `execution` accepts a cycle and boolean retry, ci_repair or ci_rerun flags.
  The allowance check uses a copy of the original ledger.

The view includes unresolved publications for this target. Additional
`publications` must be paths in its original journal. Reconcile active claims
and uncertain sends in the original workflow before retrying. Inspection
never dispatches an action or establishes readiness. Use `next_after` to
page through the actions and `next` to page through explicit progress
records. Both limits range from 1 through 100. Progress records can contain
the original private text. The routine actions view omits prompts and report
bodies.

## Interpret spending

Review cycles, retries, repairs and reruns come from the retained budget.
For linked development work these counters belong to the original run.
Attempt counts and SDK receipts cover the selected subject. A receipt ID
contributes once, including when a completion response survives a refresh.

The cost section sums verified SDK receipt amounts to twelve decimal
places. Estimated API value, known partial estimates, provider reports and
charges are separate. An absent amount is null. A partial sum has
`complete: false`. The unverified count includes attempts lacking SDK
evidence, such as externally hosted work. No invoice can be inferred from
a subscription estimate.

Both reporting commands return a nonzero exit status on inspection errors.
The diagnostic on standard error omits raw provider output. An unknown
dispatch outcome requires checking the original evidence before retry.

## Structured CLI errors

Use `dk-workflows --diagnostics-json publication prepare --input request.json`
with the usual publication arguments. The leading flag routes failures to a
single JSON diagnostic on standard error and suppresses progress there.
Standard output retains the command's normal result format. Keep both streams
private. Diagnostic actions can include selected file paths and run identifiers.

A preparation error precedes dispatch of that request. If the journal reports
an earlier pending operation, the diagnostic retains its path and unknown
outcome even during preparation. An unknown outcome requires
inspection of the original operation before any retry. For pending publications,
the recovery report can include an argument array for read-only reconciliation.
Managed operations retain the original workflow's permission checks.

## Inspect role instructions

```sh
dk-workflows config behavior-show --skill dk-workflows:dk-ci --roles
dk-workflows config behavior-show --skill dk-workflows:dk-ci --role failure-diagnosis --section sources
```

Use `--section default` for the shipped prompt and its embedded asset path.
Use `--section effective` for the resulting prompt after applying scoped
settings. Omit the section for all fields. The sources view reports where
the override and append values originated without printing prompt bodies.
The optional `--behavior` and `--options` files apply only to this inspection.
