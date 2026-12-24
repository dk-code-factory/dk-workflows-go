# Run and recover managed development

Use `develop` or the plugin's `dk-develop` for a GitHub issue or a request
that starts before a PR exists. The supported path is:

1. Go admits and retains the original request. It runs `dk-issue-alternatives`
   and verifies a sourced selection before releasing implementation.
2. A native worker implements the accepted approach in the managed worktree.
   Go compares file effects, records owned changes and prepares their commits.
3. Under the original initial-publication authority, Go publishes the first
   code to its owned branch and creates an open draft PR.
4. The same workflow ID enters the configured `dk-pr-iter` ownership route.
   The managed fix controller completes its selected repairs, validation,
   reviews and finalizers. A relevant change can refresh affected work.
5. With separate original readiness authority, Go rechecks the applicable
   scoped decisions and the full iteration evidence for the current published
   head before it marks the draft ready.

An admission without a prepared runtime and explicit model can be inspected
but cannot start alternatives. An admission without an owned workspace can
complete alternatives and stop at implementation. Without initial-publication
authority, accepted commits stop at the draft prerequisite. Without readiness
authority, a complete selected iteration leaves the PR draft. The complete
upstream default fix and incoming-review plans can still select unavailable
controllers. Select a plan for which the needed controllers and sources are
available. [Capability inventory](../FEATURES.md)

## Set up a small Go change

Use an absolute Git checkout with a GitHub origin. Use a current `gh` account
that owns the resulting PR and can read the repository, its checks and branch
rules, push the managed branch and create the draft. Other permissions are
checked at the action. On Linux, prepare the SDK runtime, install and sign in
to your selected provider, and select a model. Keep the same profile and private
state roots for continuation. [Native setup](../README.md#native-setup-and-a-leaf-run)

Use `dk-workflows setup --directory /absolute/checkout` or MCP `inspect_setup`
to see effective settings, governing repository guidance and required
integrations. A manifest or a tool discovered on PATH does not establish current
credentials or permission. [Setup and configuration](setup.md)

The [example request](../examples/development/request.json) assumes the checkout
has `parser_test.go` with the active Go test `TestRegression`. Replace the
absolute directory, task, test path and name, admission key, base and exact draft
fields for your own request. Change the selected test operation in `inputs` to
match the path and name. To start from a GitHub issue, add its canonical URL as
`development.issue` and preserve it in the original request. Keep `pr` empty.
`link_pr` permits the retained association. `initial_publication` supplies
separate authorization for the exact first draft. `manage_readiness` authorizes
ready and re-draft transitions for that workflow. Merge has its own authority.
[Development request fields](development-requests.md)

Use the relevant settings example in an isolated XDG config root, or merge the
entries into your repository's applicable settings. Arrays replace earlier
values. Review the task list and finalizers before applying settings to existing
workflows. The examples use the normal default permission for owned repair
pushes. A policy or missing repository permission can still block a push.

- **CI mode** uses [settings-ci.json](../examples/development/settings-ci.json)
  at `XDG_CONFIG_HOME/dk-workflows/v2/user.json`. The example omits
  `broad_location`; CI is the default when no scope selects another location.
  Set `"constraints": ["no_local_broad"]` inside the request's `validation`
  object when it must forbid local broad execution across scopes. Configure the
  repository CI to run on the draft's published head. Go pushes each repair
  round, waits for the selected checks on that exact published head and the
  latest applicable Actions attempts,
  diagnoses a terminal failure and prepares the next repair within the retained
  allowance. Broad local builds, suites, formatting checks and linters are
  blocked in this mode.
- **Local mode** uses [settings-local.json](../examples/development/settings-local.json)
  at the same settings path in a separate run. It selects the local validation
  task and an ordinary current-head reviewer. Go runs the selected local checks
  on a repair candidate before it can commit and push that candidate. A failed
  candidate stays local for repair. Before marking ready, Go checks that the
  published tree matches the validated work and verifies the selected
  current-head iteration and applicable required GitHub checks.

The named targeted Go test and its necessary compilation are available in both
profiles without a decision prompt. Changing source or making a publication
can still require a scoped human decision. A worker can select only the
registered validation operation. The test path, compiled inputs and applicable
profile bind the execution receipt. [Validation policy](../README.md#validation-profiles)
[Repair rounds](fix-cycles.md)

## Start, answer and resume

Save the adapted JSON as `request.json`. Keep it private if it contains
unpublished work. For the CLI, use:

```sh
dk-workflows develop start --input request.json --runtime /absolute/native --provider codex --model MODEL
dk-workflows develop status --id WORKFLOW_ID
```

In the host, invoke `dk-develop`. It sends the same structured input to
`dk_workflows_go.start_workflow`, including the skill
`dk-workflows:dk-develop`. It waits using the returned ID. Use
`workflow_status` or `wait_workflow` to inspect that ID if still active.
Use `list_workflows` or `develop list` to find the accepted request after an
uncertain start response. The admission key helps locate the original run.

For a decision report, use its exact question ID and governing fingerprint.
Supply the user's original statement and the supported interpretation.
For an alternatives choice, the interpretation names a feasible option.
For an action permit, include `"permit": true` only when the user explicitly
authorized that exact action. Use the host's `answer_workflow` with the run ID
plus those fields, or write those fields to a private `answer.json` and run:

```sh
dk-workflows develop answer --id WORKFLOW_ID --input answer.json
dk-workflows develop resume --id WORKFLOW_ID --runtime /absolute/native --provider codex --model MODEL
```

An answer records the scoped choice. Explicitly resume with
`resume_workflow` or `develop resume` after checking the retained result.
Keep the same accepted request, permissions and runtime settings. Use retry
only for a task eligible for explicit retry, or the exact recovery claim when
reported for an interrupted native attempt. Resume retains original results,
the allowances already consumed and valid completed siblings. A decision can
pause a path, kind of change or semantic action and its dependents while
independent work proceeds. [Decision policy and reports](decision-policies.md)

## Recover the original run

| Observation | Action and expected behavior |
| --- | --- |
| External push, base movement or changed governing input | Inspect the current run and resume. Compatible changes integrate while preserving foreign files and history. Unresolved conflicts or changed authority stay blocked. A confirmed stale workflow-managed ready state returns to draft during workflow execution, even on the same head when a successful scoped integration read proves its evidence changed. Earlier receipts remain historical. |
| Interruption during an edit or commit | Resume the original ID and inspect retained source-effect or commit receipts. Go reconciles the exact candidates and index/worktree ownership. A missing or uncertain effect stays unresolved. |
| Interruption during a push, draft creation or ready transition | Inspect the original journal operation and resume the same request. Go checks the remotely observed effect and reconciles the original intent. An uncertain send cannot be repeated. GitHub changes outside the last observation can require another current read. |
| Closed or merged PR, missing source branch, or lost permission | Closed and merged PRs stop the retained workflow. Go does not implicitly reopen, replace or recreate resources. For an unavailable read, restore access and inspect the actual lifecycle before retrying the original request. |
| Missing, cancelled, skipped, pending or unavailable required check | Keep the PR draft. Restore the required check or wait for the current head and attempt to finish. Old success cannot substitute for current evidence. A verified Go flake can support an authorized bounded rerun; it cannot turn failure into success. |
| Missing or revoked connector, or changed documentation | Restore the original exact connection, operation and source scope. Unavailable or denied reads block dependent work and suspend readiness without changing the remote draft state. For changed documentation reported as `needs-refresh`, explicitly retry with the original run ID. Only the affected task and its dependents consume fresh evidence. External evidence cannot grant execution or publication permission. |

An earlier `ready_at_completion` receipt reports the head that was accepted.
Passive status can leave current `ready` unknown. Explicit resume rechecks the
current obligations. [Readiness and offline acceptance](development-readiness.md)

## Integration and verification limits

Configured independent reviewers, issue-backed named Go flaky-test evidence,
versioned HTTPS documentation and scoped GitHub, Jira Cloud and registered
HTTPS MCP/plugin reads have bounded interfaces. See
[reviewers](independent-reviewers.md), [flake evidence](ci-flakes.md),
[documentation sources](versioned-documentation.md) and
[integration preflight](integration-preflight.md).

Release smoke tests and ordinary workflow fixtures make no authenticated
service calls. The two-mode acceptance test uses real local Git and simulated
providers and GitHub. It exercises the regression, draft, repair and restart
through readiness.

A dedicated GitHub fixture observed a queued attempt through success on the same
published head. It also verified a current named-test declaration and rejected
the classification after withdrawal on the same failed head and attempt.
Separate Go broker checks confirmed changed documentation and connector
credential revocation. In a separate source-only fixture, Claude completed the
initial document, connector and independent reviews. A missing connection
blocked only its own review. After the document changed, a bounded retry on the
same workflow ID refreshed its review and reused both sibling results. Revoking
the connector then blocked only its review and preserved the other results and
all original receipts. Both native providers passed the restricted assignment
and selected Go test. Their managed fixtures resumed after interruption at
draft creation, preserved the original receipts, and passed CI on the repaired
heads. The controller then marked each original PR ready on its passing head.
Running the fixtures requires a source checkout, dedicated services and
explicit authorization for the named repository, provider and scenario.
[Live verification inventory](https://github.com/dk-code-factory/dk-workflows-go/blob/main/scripts/live-fixture/README.md#verification-inventory)
