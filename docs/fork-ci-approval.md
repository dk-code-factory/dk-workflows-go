# Automatic fork CI approval

A configured `dk-workflows:dk-pr-review` plan can select
`dk-workflows:dk-ci-approve` followed by `dk-workflows:dk-ci` in its finalizers.
When all selected tasks complete without findings or blockers, including at least
one current configured reviewer stage, Go automatically approves eligible fork
execution gates. `permissions.approve_fork_ci` defaults to true and is separate
from posting PR approvals and merging. No additional user confirmation is needed.

This is a bounded controller port. Default review orchestration still fails
preflight on other unavailable controllers. Scheduled start/end reviewers alone,
empty reviewer lists, incomplete optional work, caller-supplied readiness and
reviews that discover candidates (even if later rejected) cannot grant approval.
Complete candidate-disposition coverage remains separate work. Select only
implemented controllers in a configured plan; unsupported work is never omitted.

The incoming PR must belong to another author, be open and non-draft, and have a
clean checkout at its exact head. Known personal accounts count as the caller.
Go rechecks source bytes, discussion and threads, selected setup/configuration,
current permission and binding decision policies before dispatch. Set the owning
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
