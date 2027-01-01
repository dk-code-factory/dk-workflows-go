# Automatic fork CI approval

A configured `dk-workflows:dk-pr-review` plan can select
`dk-workflows:dk-ci-approve` followed by `dk-workflows:dk-ci` in its finalizers.
When all selected tasks complete without findings or blockers, including at least
one current configured reviewer stage, Go automatically approves eligible fork
execution gates. `permissions.approve_fork_ci` defaults to true and is separate
from posting PR approvals and merging. No additional user confirmation is needed.

Scheduled start/end reviewers alone,
empty reviewer lists, incomplete optional work, caller-supplied readiness and
unresolved findings cannot grant approval. Independent verification can
dismiss a candidate while preserving the original review report. Confirmed,
uncertain and conflicting findings still block approval.
Configure at least one ordinary reviewer. Unsupported work blocks the plan.

The incoming PR must belong to another author, be open and non-draft, and have a
clean checkout at its exact head. Known personal accounts count as the caller.
Go rechecks source bytes, discussion and threads, selected setup/configuration,
current permission and binding decision policies before dispatch. Unfinished
managed PR task claims block approval. The controller checks again after
the final gate listing, including on a no-op. Set the owning
`permissions.approve_fork_ci` to false for analysis-only work; the explicit
`inputs.analysis_only: true` marker also withholds approval. Prose cannot supply
readiness or grant a mutation capability.

Discovery enumerates every page of the unfiltered workflow-run listing. Eligible
runs have event `pull_request`, the exact reviewed head/fork/branch, an
`action_required` status or conclusion, zero jobs for the same run attempt and no
pending deployments. Deployment gates and failed test runs receive no approval.
If GitHub omits run PR associations, the open-PR listing for the fork owner and
branch must return exactly one PR matching the reviewed source and numeric
repository IDs. Empty, unavailable or ambiguous evidence blocks approval.

Approval uses `POST /repos/{owner}/{repo}/actions/runs/{run_id}/approve`, requiring
GitHub Actions write permission. The controller observes the original attempt for
up to 20 seconds after dispatch to allow jobs to appear; it never retries approval. The existing journal records intent first and
retains one operation per PR/run/attempt. Permission failures and lost responses
remain uncertain and cannot be resent. A new attempt is a distinct action that
requires fresh clean-review evidence.

A verified finalizer reports the PR, head, zero remaining gates, and
`operations` with private paths and receipts. A verified `noop` requires two
complete enumerations and no applicable receipt. A blocked result preserves
earlier receipts and identifies the affected `operation` when available.
An operation path alone establishes neither dispatch nor success.

For an uncertain operation, restore access and use the retained operation path:

```sh
dk-workflows publication reconcile --operation /absolute/private/operation.json
```

This path observes only the original run/attempt; it cannot dispatch. Once
execution is observed with jobs, resume the original workflow to recheck its
review evidence and continue to CI. Changed attempts and jobless transitions
remain uncertain. GitHub exposes no actor-specific approval receipt, so observed
execution is not attributed to the caller. Execution approval reports
`ci_success: null`; only the following live CI controller can establish success.

The approval endpoint cannot atomically compare PR head or run attempt. Live
pre/post observations detect drift but cannot eliminate every external race.

## Standalone review followed by a merge request

Use `dk-workflows ci bridge --directory CHECKOUT --input REQUEST.json`.
The private request must include `kind` equal to `merge-pr`, `analysis_only`
equal to false, the canonical `pr`, the full reviewed `head` and live target
`base`. If a separate `target` is supplied, `base` names the historical PR
base and `target` the live tip. Optional `review_options` and `upstream`
select the incoming-review configuration.

The optional `evidence` field accepts an original interactive incoming review
workflow ID or its canonical private `run.json` path. Use the same checkout.
The bridge verifies admission, completed tasks, native originals, the saved
approval result, actor, PR identity, discussion and effective configuration.
It returns one of four actions without publishing anything.

* `reconcile` identifies outstanding publication paths before any new
  discovery. Reconcile the original operation or resume its owner.
* `approve` identifies a matching review. Resume `resume_workflow` through
  the original workflow manager so its live finalizer can rebuild authority,
  recheck current gates and reconcile outstanding effects.
* `review` requires a managed incoming review. Use the returned options and
  resume the original run when available. The controller rebuilds current
  evidence and handles approval through its configured finalizer. Check
  `reason` for missing originals, stale evidence or unavailable sources.
  A rejected reference never supplies replacement invocation options.
* `observe-ci` means no execution gate was found. Check actual CI separately.

Use `ci snapshot` with the same arguments to check the clean head, source,
discussion, setup and selected configuration twice and obtain a private
context digest. Neither that digest nor an imported evidence file grants
dispatch. Go retains the original native task evidence. After the finalizer
runs, it repeats discovery even on a no-op. Re-enter the authorized merge
flow only after independent CI and live review checks succeed.
