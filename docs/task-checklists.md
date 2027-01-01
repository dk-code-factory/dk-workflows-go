# Task checklists

Add `"checklist": {}` to a task spec to request the standard checklist with
three follow-up checks. The task's role, skill, inputs and selected options
determine extra duties. Workflow completion requires an explicit
`options.completion_plan`. An empty plan selects no finalizers.

For example, this fragment adds a local requirement and allows two checks.

```json
{
  "checklist": {
    "required": true,
    "max_checks": 2,
    "items": [{"id": "offline", "text": "Verify offline replay."}]
  }
}
```

Use the claim ID from `task start` to record the primary result. A complete
primary report can supply every checklist outcome immediately. If it omits
the checklist, the response reserves a round and returns the original claim,
the items and the path to the primary result.

```sh
dk-workflows task start --spec task.json
dk-workflows task record --spec task.json --claim "$claim" --original primary.txt --input primary.json
dk-workflows task inspect --spec task.json
dk-workflows task check --spec task.json --claim "$claim" --round "$round" --original followup.txt --input followup.json
```

The follow-up JSON must include a `checklist` array with every assigned `id`
exactly once. Each item must have `status` set to `completed` with a nonempty
`evidence` array of references, or `unfinished` with a `reason`. Set the
top-level `complete` boolean to true only when every item is complete.
An optional `findings` array contributes to the retained findings.

After interruption, repeat `start` with the same spec to recover a pending
round. Replaying an identical response returns that round's original decision.
A conflicting response is rejected. Exhausting required checks blocks reuse.
Optional checks report omissions and permit reuse of otherwise cacheable
analysis. Changing the checklist alone retains the primary result and
supplemental findings while requesting a new check.

The SDK's `go_checklist` has separate execution evidence requirements.
These contracts cannot be combined. A follow-up cannot replace native
evidence, authorize publication or recover a different assignment.

## Review budgets

A retained run starts with up to five review cycles, one retry per task and
cycle, five CI repairs per cycle and three CI reruns per head. Set
`options.process_limits` in the spec to lower any of these ceilings.

```json
{"review_cycles":2,"retries_per_task":0,"ci_repairs_per_cycle":1,"ci_reruns_per_head":1}
```

Use `task start --run RUN --cycle CYCLE` with the task spec. Use `--retry`
for a retry in the same cycle, `--ci-repair` for a repair or
`--ci-rerun --head SHA` for a rerun reservation. CI work uses an existing
cycle or cycle zero when omitted. These flags reserve allowance only.

After all review cycles have been used, the coordinator may record an explicit
user grant with `task continue --spec task.json --run RUN --input grant.json`.
The coordinator must verify the authorization and its source. A locally
recorded grant does not authenticate the user. A grant file looks like this.

```json
{"request_id":"msg-101","authorization":"Allow one additional review cycle","source":"conversation/101","cycles":1}
```

Use the original request ID for retries. The same grant can be replayed
without adding cycles twice. A grant adds one to five cycles (default five)
and leaves claims, completed results and CI and retry spending unchanged.
A linked development PR shares the original repository's allowance.

## Interrupted hooks

A hook task carries its position in `options.cycle_hook` and the selected
list in `options.hook_phase`. Start it with the original `--run`. The
occurrence already identifies the cycle. The hook consumes no review or
CI allowance.

If a worker stops, verify its effects before using `task start --recover ID`
with the original assignment. To retire an ordinary claim without starting
another worker, use `task invalidate --spec task.json --recover ID --input reason.json`.
The reason file needs a nonempty `reason` string. Omit the recovery ID for
a settled task. Managed work and checklists keep their own recovery paths.

Changing a hook list requires reconciliation. Inspect the existing phase with
`task inspect --spec task.json` and resolve any active claims. Then run
`task reconcile-hooks --spec task.json --input change.json`. Supply the
observed `hook_snapshot` as `expected`, the reason for the change, and the
replacement phase. For example, removing all hooks uses an empty list.

```json
{
  "expected": "<observed snapshot digest>",
  "reason": "Checked prior effects and removed the remaining hooks.",
  "phase": {
    "occurrence": {"process": "pr-fix", "run": "run", "cycle": "one", "phase": "before_cycle"},
    "hooks": []
  }
}
```

A changed snapshot or active hook blocks the update. Unchanged completed
positions can still be reused after reconciliation.

## Reassessing an initial fix review

A material change to a completed initial fix assessment, comparison, selection
or alignment requires a direct user request. Keep the original request as
a JSON file with its stable `id`, message `source`, exact `instruction`,
`"origin":"user"` and `"skill":"dk-workflows:dk-pr-review-alternatives"`.
The coordinator must verify the request before using it.

Prepare a separate authorization file that points to that artifact.

```json
{
  "request_id": "message-104",
  "authorization": "Reassess the initial comparison with the revised scope.",
  "source": "/private/workflow/message-104.json"
}
```

Run the command for one rebuilt stage. Preparation returns a bound spec
without starting work or spending a cycle.

```sh
dk-workflows task reassess --spec rebuilt.json --input authorization.json > bound.json
dk-workflows task start --spec bound.json --run "$original_run" --cycle "$new_cycle"
```

Use the bound spec for recording and recovery. The task store checks the
original result, current inputs, direct request and original run again at
admission. CI repairs and reruns cannot substitute for a review cycle.
A superseded request ID cannot authorize another reassessment.

For a managed initial fix stage, use `task prepare` with the original
`run`, an explicit review `cycle`, one rebuilt alternatives descriptor in
`tasks`, and the authorization object above as a top-level `reassessment`
field. This command claims work and charges the review allowance on a new
invocation. The controller stores the binding. Reopen by task key without
resubmitting the binding. Retain the original request file unchanged for
recovery and later verification. A new assessment or comparison can make
dependent stages stale. Check `task legacy-alternatives-plan` before
continuing.

## Binding repository instructions

Use `dk-workflows task bind --directory "$checkout" --spec draft.json > task.json`
to prepare a standalone task with the live repository instruction selection.
Review the updated assignment before starting. Use the same checkout for
subsequent commands. A Git capture uses the checkout in the spec.

The binding covers the selected policy and file contents. A repository with
no instruction sources or saved selection keeps its existing fingerprint.
Excluded sources cannot be passed as resources, instructions or inputs,
including through directory traversal or a symlink to an excluded file.
Capture also checks retained behavior and skill option selections. Rebuild
an assignment when the selected invocation, role prompt or governing limits
change. Binding guidance alone does not rewrite those selections.

## Batch claims

Use `task start-batch --spec batch.json` with a nonempty `specs` array of
task specs for the same PR or repository. An optional `recover` object maps
task keys to their exact active claim IDs. Run, cycle and CI flags apply
to the entire batch. The result lists tasks in request order and includes
all unfinished claims on the subject.

A task with an active claim and no recovery entry returns `recover_required`.
Eligible siblings may start. A wrong explicit claim, a duplicate task key
or a budget error rejects the batch before committing claims or spending.
If a response is lost, repeat the request without recovery IDs to inspect
the active claims before deciding which workers need recovery.

## Historical checklist completion

When the checkout has moved on, inspect the original retained assignments
with a JSON file containing a `keys` array. Use the returned task key,
observed digest, original claim and reserved round for a follow-up.

```sh
dk-workflows task original --repository "$repo" --pr "$pr" --input keys.json
dk-workflows task check-original --repository "$repo" --pr "$pr" \
  --task-key "$key" --expected "$expected" --claim "$claim" --round "$round" \
  --original followup.txt --input followup.json
```

Omit `--pr` for a repository task. The task must have a cacheable completed
primary, valid original evidence and an existing task checklist. If another
submission changes the entry, inspect the original again. Historical
completion never establishes coverage of changed inputs.

## Inspecting retained work

Use the original repository and PR to look up results, even after the working
tree changes. Omit `--pr` for repository tasks.

```sh
dk-workflows task status --repository "$repo" --pr "$pr" --run "$run"
dk-workflows task progress --repository "$repo" --pr "$pr" --run "$run" --after 0 --limit 20
dk-workflows task result --repository "$repo" --pr "$pr" --task-key "$key" --section findings
```

Status shows retained attempts, active claims, hook snapshots and review
allowances. Use `task inspect --spec task.json` to check current reuse.
The result sections are `findings`, `normalized`, `original` and `checklist`.
The first two include source paths. The original section returns the primary
text without supplemental findings.

Pass `--progress progress.json` to `task record` to save a non-null JSON
value with the terminal result in a retained run. Progress pages contain
up to 100 records. Use the returned `next` offset until it is null.
Linked development PRs keep their own progress and share the original
repository's review counters.

Use `task native-binding --spec task.json --claim ID` to inspect the expected
native host binding for an unchanged active claim. The response describes
the required observations. Only the native host can supply execution evidence.

## Saving assignments for another session

Use `task prepare` to retain ordinary task definitions and start them together.
The request file contains execution options and a nonempty list of definitions.
For example, an external inspection task could use this request.

```json
{
  "run": "review-17",
  "cycle": "one",
  "tasks": [
    {
      "kind": "task",
      "definition": {
        "skill_identity": "example:inspect",
        "responsibility": "inspect-input",
        "assigned_instructions": "Check the supplied input against the retained instructions.",
        "resources": {"guide": "review.md"},
        "instructions": {},
        "inputs": {"context": "context.txt"},
        "options": {},
        "governing_inputs_complete": true
      }
    }
  ]
}
```

New definitions store absolute paths. For older relative paths, supply
the original source directory with `--directory`. Use the repository and
PR flags on each command, omitting the PR for repository work.

```sh
dk-workflows task prepare --repository "$repo" --pr "$pr" --input request.json
dk-workflows task resume --repository "$repo" --pr "$pr" --run review-17 --explain
dk-workflows task saved-spec --repository "$repo" --pr "$pr" --task-key "$key"
```

The preparation response supplies the assignment and its checklist.
Pass `--task-key` with the subject flags in place of `--spec` to record
or check a saved assignment. For another preparation use a task entry
such as `{"key":"<saved key>"}`. Only Git target, base and head pins can be
updated alongside a key. Supply a new full definition to change other
inputs. An active claim retains its original definition.

Resume is read-only. With `--run`, it shows hooks, finalizers and completion
work for the selected run alongside reusable ordinary tasks from any run.
Active claims remain visible. Use `task status --run` to list attempts
specific to one run. A missing input blocks only the corresponding row.
Diagnostics point to the retained entry or managed definition.
Use `--explain` on resume or inspect to see reuse blockers and a comparison
of content identities without the original instruction text.

### Configured assignments

Prepare one kind of assignment per request. A `skill` descriptor selects a
fully qualified owner in `skill`, one of `tasks`, `reviewers` or `finalizers`
in `selection`, and a zero-based `index` in the flattened plan. The
definition's skill identity must match the selected runner. Identical
reviewers at different positions receive independent claims.

A `hook` descriptor selects its phase and index. Prepare one hook at a time
with its original run and cycle. A `finalizer` descriptor selects an index
or a unique skill name in `finalizer`. A `completion` descriptor selects the
fix coordinator's completion plan, including an explicitly empty list.
Hooks, finalizers and completion tasks keep the original run without
spending another review cycle. These operations prepare assignments only.
They grant no permission to publish or change a repository.

Use `--compact` on prepare to return the full assignment only for new
invocations. For a saved task, `task finish` records either the primary
response or a reserved follow-up when `--round` is supplied.

```sh
dk-workflows task finish --repository "$repo" --pr "$pr" --task-key "$key" \
  --claim "$claim" --input report.json --original original.txt
dk-workflows task finish --repository "$repo" --pr "$pr" --task-key "$key" \
  --claim "$claim" --round "$round" --input check.json --original check.txt --compact
```

For a nested reviewer, copy the selected runner assignment's
`options.workflow` into the reviewer descriptor's `workflow` field.
Set `kind` to `skill`, `skill` to `dk-workflows:dk-pr-reviewers-run`,
`selection` to `reviewers`, and supply the flattened reviewer index and
a native execution contract. Leave the runner options on the parent.

Preparation resolves the parent instructions, limits, permissions and
design evidence again. When enabled, simplification is the final reviewer.
Its assignment follows the workflow's priority and scope even for a
replacement reviewer. Changing the simplification scope refreshes that
reviewer while unaffected siblings retain their evidence.

For the bundled PR simplifier, each actionable finding must include
`path`, `line`, `description`, `complexity_reduced`, `edit_scope`,
`priority`, `priority_tradeoff`, `behavior_preservation`, `verification`
and the boolean `touches_untouched_code`. The controller checks the line
against additions in the current GitHub patch and rechecks the PR revision.
A proposal that reaches outside the changed hunks also requires the
governing option and a `related_reason`. Put other suggestions in
`deferred_observations`. A review with no actionable recommendations
returns an empty `findings` array. The verifier still assesses the benefit
and whether the proposed scope is justified.

If a hook's configuration changes during execution, the old spec may no
longer pass live validation. After stopping the worker and inspecting its
effects, use the subject and task key to retire the exact active claim.
Then reconcile the observed snapshot with the new phase before preparing
the hook again. A completed checklist cannot be reset through this path.

```sh
dk-workflows task invalidate --repository "$repo" --pr "$pr" --task-key "$key" \
  --recover "$claim" --input reason.json
dk-workflows task reconcile-hooks --repository "$repo" --pr "$pr" --input change.json
```

### Inspecting original alternatives evidence

Run `dk-workflows task alternatives-history --repository "$repo" --pr "$pr"`
to locate the retained workflow owner and comparison kind. Include
`--skill dk-workflows:dk-pr-fix` to prefer a retained fix chain when both
owners have work. A route can include interrupted work.

Add `--task-key "$key"` to inspect one original report. This checks the
saved capture, original checklist and applicable native evidence without
requiring the installed resources to match. The result is design context.
It grants no authority to publish and still requires a current alignment
check. Individual reports do not establish a complete decision chain.

Use `dk-workflows task legacy-alternatives-plan --repository "$repo" --pr "$pr"`
to inspect a retained whole-problem chain. Specify
`--skill dk-workflows:dk-pr-fix` to see how a fix workflow would consume
the same evidence. Each stage must have its original native proof and
dependencies. The plan verifies comparison arithmetic and manual sources
before interpreting alignment. Missing work returns the next assignment.
Damaged work returns its recovery key.

A review mismatch requires independent verification. A fix workflow can
use the required changes directly. Both still require current alignment.
The command cannot post a review or approve a change. It leaves chains
that require impact reassessment for the impact controller.

### Checking the impact of a PR update

Run `dk-workflows task alternatives-impact --repository "$repo" --pr "$pr"`
for a retained incoming whole-problem review. This reads the PR and target
branch from GitHub. It checks the saved impact report against the live body
and head, the scoring and selection settings, and the evidence for the
original decision. A refreshed choice must consume the exact impact result
if that result assessed an older choice.

Material or uncertain impact calls for new analysis. A nonmaterial change
can retain the comparison, with current alignment required for a selected
design. Independent verification must use the same Git revisions. Even
confirmed mismatches stop at `publication_blocked` in this command.

### Inspecting a per-decision plan

Use `dk-workflows task assessed-plan --repository "$repo" --pr "$pr"`
to inspect a shared purpose assessment and its architectural decisions.
The plan requests a comparison and selection for each questionable
decision. It checks their interactions before alignment. A missing stage
returns the next descriptor with dependency keys. A retained stage with
damaged evidence requires recovery. Manual choices need their original
cited file. This read-only plan provides design context and does not start
workers, post feedback or establish alignment with the latest code.

To run the initial assessment, use the returned `next_task` as the only
entry in a `task prepare` request. Supply the run and cycle. Complete its
definition with the original resources, instructions, inputs, options,
Git checkout and pins, native execution contract and
`governing_inputs_complete`. Keep the selected provider and dependency
keys. The controller derives the role, instructions, limits and result
paths. For alignment, supply `alternatives_current_pr` containing the
PR body and matching `headRefOid`. A manual selection needs a
`user_choice` file cited by its exact path.

Use `task finish` with the worker's native evidence and checklist, then
inspect `task assessed-plan` again. Recover interrupted work using the
saved key and exact active claim. Initial assignments reject changes to
settled inputs. They cannot authorize a new comparison or publication.

When the plan returns `choice_pending`, inspect `scores` and `weights`.
Only ask the user if `can_prompt` is true. After an explicit answer,
prepare the saved selection in a new cycle of the same run. Provide the
exact option ID, the user's original file and the comparison digest from
`next_task`. For example, a preparation request can look like this.

```json
{
  "run": "review",
  "cycle": "answer",
  "tasks": [{
    "key": "<next_task.key>",
    "user_choice": {
      "choice": "smallest",
      "path": "/private/choice.txt",
      "comparison_sha256": "<next_task.comparison_sha256>"
    }
  }]
}
```

The worker must report the supplied feasible choice in manual mode,
cite the file and explain rejected options. This path cannot replace
an already settled choice.

### Explicitly requesting a new comparison

For a direct user invocation of `dk-workflows:dk-pr-review-alternatives`,
retain the original request as a private JSON file. Its fields are
`id`, `source`, `instruction`, `origin` set to `user` and `skill` set to
the fully qualified skill above. Preserve the exact instruction, stable
message ID and source. Keep each request in a separate file.

```sh
dk-workflows task assessed-plan --repository "$repo" --pr "$pr" \
  --input "$original_request"
```

Once the explicit request has reached alignment, planning reads the live
PR through GitHub. A changed head or body returns `alignment_blocked`.
A saved alignment remains historical context when inspecting without
`--input`. The consumer's effective settings, including any `--options`
file, control whether assessment is enabled. Use `--analysis-only` to
withhold the proposed rejection even when `permissions.post_review` is
enabled. With either restriction, a confirmed mismatch returns
`publication_blocked`. Planning never posts a review.

The plan keeps the shared purpose assessment and starts a fresh inventory.
Prepare the returned descriptor in a new cycle. Verify the supplied paths
and Git revisions before starting it. The same request resumes its next
missing stage across restarts. A new request cannot take over unfinished
work or inherit an earlier user choice. Preserve the prior request files
and results for validation.

### Agreements during comparison

The native reviewer reads the original discussion, direct instructions
and any scoped Decisions handoff. Keep conditions, exceptions and excluded
choices explicit. Identify the source and scope of conflicting advice in
the relevant rationale, tradeoffs or reason. Permission to reconsider an
approach allows comparison only.

The fixing coordinator reconciles the resulting comparison against current
sources before dependent work. An unresolved agreement question blocks
that work even when ranking is automatic. On restart, the same comparison
can supply evidence without reopening the ranking. Read-only review and
direct analysis confer no edit or publication permission.

### Governing evidence for ordinary tasks

When alternatives are enabled, review and fix assignments wait for the
governing plan. The controller attaches original files to the assignment
and checks them again before accepting work. It preserves the ordinary
task's Git revisions. A refreshed design can therefore require a new task
capture even if the task itself did not change.

Review tasks receive `alternatives_governing_` inputs or the original
applicability evidence for a skipped comparison. Fix tasks and completion
receive `alternatives_fix_governing_` inputs. Leave those names to the
controller. The saved design does not authorize publication.

For a request limited to changing the decision inventory, include
`"scope": "inventory"` in the original request file. This preserves a
comparison and its settled selection only if the original inventory file
can be verified, the full decision is unchanged, and the target revision
matches. The plan evaluates new or changed decisions and rechecks
interactions and alignment. Omit the scope when the user asks for a fresh
comparison of every decision.

### Resuming whole-problem assignments

To continue a legacy chain, use the descriptor from
`task legacy-alternatives-plan` with the original definition and a single
`task prepare` assignment. The initial descriptor uses kind `alternatives`,
stage `assessment`, the review or fix workflow as `skill`, and an empty
`dependencies` object. Assessment and comparison use the configured
whole-problem reviewer. Later stages use the workflow owner. All require
a native contract, complete inputs and a mandatory checklist.

Automatic stages retain the original Git pins after the author's branch
moves. Alignment and impact need a captured PR body and head. Review
mismatches require independent verification. A fix workflow consumes
the required changes without posting a review.

### Incoming review

Configure at least one ordinary reviewer in `dk-pr-reviewers-run`. The shipped
list is empty. Simplification runs alongside the selected reviewer stage and
cannot satisfy ordinary coverage on its own. An unavailable required reviewer
blocks the handoff. A clean discovery records verification as inapplicable.

When candidates exist, the bundled sequential verification task uses the
owner's `finding-verification` behavior and the original candidate evidence.
The private result retains confirmed findings and uncertain IDs separately.
A rejected finding leaves the active list only after a distinct native receipt
supports the disposition. Confirmed and uncertain findings still block a clean
fork CI approval.

Set `analysis_only` in the workflow inputs to retain private results without
posting a review, approving fork CI, approving the PR or merging it. CI
observation still follows the configured finalizers. Posting confirmed findings
requires current discussion and changed-line evidence. The private handoff
alone cannot authorize dispatch.

New bundled task assignments record the content digests of the behavior
resolver, skill entry and any shipped role prompt used by the assignment.
An override replaces the shipped prompt. An append still depends on it.
These resources participate in the task fingerprint and native evidence
binding. Existing caller labels are preserved. Reopening a definition
saved before this feature keeps its original resource set.

## Native capability preflight

Run `dk-workflows task preflight --input host.json` before claiming work.
Supply the selected invocations after applying configuration defaults and
the installed host inventory. Each occurrence needs a unique location.

```json
{
  "calls": [
    {"location": "reviewer", "invocation": "example:code-review"}
  ],
  "available": ["example:code-review"],
  "capabilities": {
    "delegation": true,
    "models": {"example-model": ["medium", "high"]},
    "native_evidence": {"availability": "available", "invocation_results": true}
  },
  "native_reviews": {
    "reviewer": {"schema": 2, "required": true, "skill_version": "1", "passes": []}
  }
}
```

Check `ready` in the returned JSON. Missing skills, unsupported agent
settings and missing review evidence produce a negative report. Malformed
requests return a command error. Reviews with passes require child results.
If the host supplies tool observations, it must supply a complete inventory.
Otherwise the child results must report required driver completion.
The command reads supplied capabilities only. It launches no work and
grants no permission. Live execution still checks the actual host and results.

## Historical alternatives assignments

Preparation and reopening recognize the older architecture names for
alternatives skills, stage inputs and owner settings. Conflicting aliases
block the assignment. Reading a saved definition leaves its original
record and attempt history intact.

For a descriptor with references to a renamed upstream distribution,
project the replacement paths into a separate file for review.

```sh
dk-workflows task convert-descriptor --input old.json \
  --distribution-root /absolute/path/to/dk-workflows > converted.json
```

Only exact bundled resource and instruction paths under that directory
are translated. Omit the root to convert contract names alone. The command
does not load those files or change the task store. Ordinary preparation
still verifies the selected resources and current governing inputs.

### Checking a previously posted rejection

Use `task legacy-alternatives-plan --skill dk-workflows:dk-pr-review`
with `--repository`, `--pr` and `--operation` pointing to the verified
review journal file. This reads the original independent verification,
the current PR head and the submitted review. The review must request
exactly the verified changes without inline comments. A rejection on
the same head stops ordinary review. After a new head arrives the
evidence serves as historical design context and ordinary review remains
due. This command cannot publish a review.

For an assessment with scoped decisions, use `task assessed-plan` with
the same review skill, PR, repository and operation. A newer head retains
the consumed decision records in order, including independent verification.
For an explicit comparison add `--input direct-request.json`. This form
requires the original request and alignment with the current PR head and
body, even when a prior rejection was verified.

To start an ordinary managed review task after the author updates a
rejected PR, put the absolute path of that verified journal file in
`definition.options.alternatives_review_operation`. Set
`definition.git.head` to the full current commit ID and check it out.
The task controller selects the original assessment type, confirms the
review is still present and captures its journal and governing evidence.
It checks them again during recovery and completion. A dismissed review,
the original rejected head or a different checkout blocks this handoff.
The task still needs its own ordinary review results.

### Drafting a whole-problem decision

Run `task alternatives-decision --repository "$repo" --pr "$pr" --input draft.json`.
Pass the exact PR text as `body` and the accepted `comparison` and
`selection` task keys from the plan's references. To reuse a selection
after a nonmaterial change, include the `impact` key. This checks the live
PR and requires its current body.

The command returns a proposed body. It recalculates scores under the
original rubric and includes the reasons for accepting or rejecting each
option. Only the Alternatives decisions subsection under the configured
heading changes. An existing Architecture decisions heading is preserved.
The command cannot authorize or submit an edit.

### Recovering the text used for assessment

Use `task alternatives-governing-body` with `--repository`, `--pr`,
`--operation` pointing to a verified PR edit and `--input` pointing to
JSON containing the current `body`. The command walks the PR's edit
receipts backward while each change replaces only the alternatives
subsection. It returns the earlier body without writing to the PR or
journal. External changes to the latest text are returned unchanged.
Conflicting predecessors and cycles require inspection.

### Evaluating an issue before opening a PR

Use `issue alternatives-policy --repository "$repo"` to inspect the
effective issue rubric and selection policy. An optional JSON `--input`
can specify `skill` as `dk-workflows:dk-pr-alternatives` for PR policy
inspection. Both policy inspection and evaluation accept `options` for
the owner, `policy_options` for historical controller overrides and
`alternatives_options` for the provider. Later layers take precedence.

```sh
dk-workflows issue evaluate --repository "$repo" --directory "$checkout" \
  --target HEAD --input reports.json
```

Supply the original `assessment`, `comparison` and `selection` reports
in one object. The comparison's `target_revision` must equal the full
commit ID of the selected target. Include the smallest viable solution
and a distinct alternative. A manual selection must cite its nonempty
`user_source` file in `evidence`. The result includes calculated scores,
the choice or null and whether the coordinator can ask for a choice.
This command evaluates the reports in memory and grants no edit authority.

### Checking explicit incoming review references

Use `task alternatives-gate --repository "$repo" --pr "$pr" --input refs.json`
for a retained whole-problem review. Supply the plan's `references` object
with the original stage keys. Include `impact` for an impact review or
set `manual` to true to require the original direct request and current
alignment. The gate checks the configured reviewer, scoring policy,
selection settings, revision pins and original stage dependencies.
Optional `--options` applies incoming review overrides.

For a confirmed mismatch, `review_operation` names the verified rejection
journal file. With `--analysis-only` or without permission to post reviews,
a mismatch on the current head returns `publication_blocked`. After a new
commit, the verified initial rejection can provide context for ordinary
review. The gate does not post feedback or authorize an edit.

When `task prepare` returns `action: invoke` for a selection, read
`alternatives_scores` beside the assignment. It contains the original
weights and each option's ID, total, feasibility and material doubts.
Assessed selections include `can_prompt`. Whole-problem selections
include the scoring profile. The controller recomputes this information
for the invocation. It is absent from stored assignments, reuse responses
and unresolved claims.

For ordinary managed review after a nonmaterial update, put the incoming
gate's stage keys, including `impact`, in
`definition.options.alternatives_evidence`. Use the same full Git IDs for
head, base and target as the impact record. The controller checks out no
code. It requires the current head to be checked out and rechecks the live
body before admitting the review. Even when comparison was skipped, the
task captures the original applicability result and current impact.
A previous rejection can instead be supplied as `review_operation` within
`alternatives_evidence` without an impact key.

### Completing a historical alternatives checklist

When the primary result is complete, pass only the saved task key in
each `task prepare` descriptor to reopen the retained checklist. A
historical assignment carries `historical_completion_only`, its original
definition, revision pins and result path. Do not request retries,
recovery allowances or reassessment for this operation.

Use `task finish` with the original key, claim and pending round. The
follow-up can supply only its own response and checklist report. It
cannot change primary evidence, progress or status. Completing the
original checklist preserves the attempt history and leaves current
alignment and ordinary review outstanding.

For a blocked design review, `task next-actions` shows the alternatives
outcome and next stage, including the decision ID when available.
Paginated `consume_result` items identify the retained task keys and
governing results. Assignment and claim pointers refer to the private
manifest. Use `task prepare` for the full instructions. Inspecting a
next action cannot establish readiness or reserve an attempt.

### Comparing a batch without starting it

Pass `task status --repository "$repo" --pr "$pr" --spec batch.json`
a JSON object with a `specs` array of task specifications. Every entry
must belong to that subject. The command recaptures inputs and compares
them with a single saved manifest. Use `--explain` for hashed changes
and blockers. Set `tolerate_missing` to true in the object to report
unavailable inputs on their own rows.

The full batch report includes findings for reusable tasks and progress
for the selected runs. With `--compact`, it shows counts and pointers
into the private manifest. Without a batch, status keeps its usual
summary of retained attempts.

### Invalidating ordinary saved tasks

After inspecting the prior work, use `task invalidate` with the subject
flags, `--task-key` and a JSON `--input` containing a nonempty `reason`.
For an active claim, stop the worker first and supply its exact ID with
`--recover`. To invalidate several inactive tasks together, omit
`--task-key` and include a `keys` array with the reason. A rejected entry
leaves the batch unchanged.

The previous attempt keeps its checklist and response references.
Prepare the saved key in a new cycle or use an available explicit retry.
The operation grants no additional budget. Specialized assignments,
publication work and SDK completion use their own recovery controls.

## Inspecting a skill plan

Use `config skill-show` for effective options and their sources.
Use `config skill-plan` with `--kind tasks`, `--kind reviewers` or
`--kind finalizers` to preserve parallel groups. Add `--resolved` to
include each configured invocation, its effective leaf options and the
zero-based index used in managed task descriptors.

```sh
dk-workflows config skill-plan --repository "$repo" \
  --skill dk-workflows:dk-pr-fix --kind finalizers --resolved
dk-workflows config skill-plan --repository "$repo" \
  --skill dk-workflows:dk-pr-reviewers-run --kind reviewers \
  --workflow owner.json --resolved
```

For the second command, use the original runner's workflow selector
containing the owner skill, task index and any owner options. The inspector
resolves that occurrence again and applies the owner's simplification
settings. Omit local runner options when using a workflow selector.

Use `config skill-preflight` to check a configured graph against a supplied
host inventory without opening a provider or starting a task.

```sh
dk-workflows config skill-preflight --skill dk-workflows:dk-pr-review \
  --repository "$repo" --stage review --available skills.json \
  --capabilities host.json --native-reviews reviews.json
```

Supply a JSON array of installed skill names in `skills.json`. Capabilities
and native contracts use the same format as `task preflight`. Contract keys
identify occurrences, including the root skill name, group and member
indices. Both indices start at zero. For example, the first reviewer of a
standalone runner has the key `dk-workflows:dk-pr-reviewers-run/reviewers/0/0`.
The optional stage selects `alternatives`, `review` or `finalizers` within
the PR workflows. Omitting it visits all stages. Inspect `ready` and the
reported gaps before scheduling work.

## Named processes

`config show --repository "$repo"` returns the saved workflow settings and
their source paths. Add `--expanded` to include default processes and resolve
owner permissions, limits, finalizers and account choices. Expansion rejects
unknown routes and processes without a coordinator. Sparse settings may
depend on a coordinator supplied by another scope.

`config preflight --repository "$repo" --process pr-fix --available skills.json`
checks the named coordinator, task purposes, grouped finalizers, hooks and
nested reviewers. Omit `--process` to check all configured processes.
The optional capability and native review files use the same format as
skill preflight. A named task location looks like
`/processes/pr-fix/tasks/read_feedback`.

Use `config show --repository github.com/o/r --section drafting --section completion`
to inspect selected effective settings. Each section may appear once. The other
choices are `workflow`, `rules`, `commit-policy`, `pr-size`, `ci-exceptions`,
`pr-partition`, `preferences` and `instruction-sources`. Supply the exact matching
`--pr` URL for partition decisions and `--directory` for checkout inspection.
Workflow sections include built-in defaults. Drafting reports each role's
winning file, while completion falls back to the bundled prompt only when
no saved prompt exists. Unselected domains are skipped.

Use `--scope user` or `--scope repo` with one or more of `rules`, `drafting`,
`completion`, `commit-policy`, `pr-size` and `ci-exceptions` to inspect a single
layer. For example, `config show --repository github.com/o/r --scope repo
--section rules --section drafting` excludes user and upstream settings.
The default scope is `effective`. A missing scoped completion prompt still
returns the bundled default.

### Previewing a task without claiming it

Use `task finalizer-plan --repository github.com/o/r --process pr-fix` to
inspect ordered groups and the files that contributed settings. Each group
contains calls that can run together. Positions count individual calls across
all groups, starting at zero.

Use `task spec --pr https://github.com/o/r/pull/1 --definition task.json`
to resolve a single definition. The file contains the inner `definition` from
a preparation item. The resulting JSON can be passed to `task capture --spec`.
Inspection reads resources and validates configuration without starting a run.
The following variants take the same PR and definition flags.

- `task skill-spec --skill dk-workflows:dk-pr-reviewers-run --kind reviewers --index 0`
  selects a skill-owned call. Use `--options FILE` and `--workflow FILE` for
  local options and the owning workflow. Skill finalizers require `--run`.
- `task invocation-spec --process pr-fix --kind task --task read_feedback`
  selects a named assignment. Omit the kind for the coordinator or use
  `--kind reviewer --index 0` for a reviewer.
- `task hook-spec --phase before_cycle --index 0 --run R --cycle C`
  binds the current hook list to its retained cycle.
- `task finalizer-spec --index 0 --run R` binds one occurrence. A unique
  `--finalizer plugin:skill` can replace the index.

Hooks and finalizers default to `pr-fix`. Use `--process` to change the
process and `--upstream` to specify an inherited repository.

### Fix completion guidance

Set `completion_instructions` on `dk-pr-fix` for additional completion
checks. A configured `completion` role override replaces the shipped prompt
and specialized instructions. Its addition follows the resolved prompt.
Custom guidance adds one read-only assessment after the selected fix plan,
including when the finalizer list is empty. The default plan incurs no
additional model call.

The assessment receives the assignment, selected stages, results and
revision. A verified native receipt, evidence, a private summary and an
explicitly empty list of remaining obligations are required. Changed
sources or settings block acceptance. The private `fix_completion` report
describes the selected plan only. Current PR readiness, review, CI and
publication still have their own checks.
