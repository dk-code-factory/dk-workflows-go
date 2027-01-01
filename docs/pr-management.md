# PR management

## Inspect ownership

Run `dk-workflows pr route --pr URL --directory CHECKOUT` for a read-only
decision. Optional `--upstream HOST/OWNER/REPO` and `--options FILE` select
the same inherited settings and invocation overrides used by the iteration
controller. The report shows the canonical PR, revision, author and actor,
host-scoped ownership, configured process and invocation. Bundled skills
also show effective options separately so inherited settings retain their
scope. Keep this report private. Starting work rechecks live identity and
the lifecycle of both branches.

## Review requests

Use `dk-workflows pr approver-handoff --pr URL --head SHA` to inspect
the publisher selection and role instructions offline. Specify an optional
`--upstream` or `--publisher-options FILE`. A null selection requires discovery.
An explicit empty list suppresses review requests. This handoff provides no
authority to publish.

Run `dk-workflows pr approvers --pr URL --head SHA --directory CHECKOUT` privately.
Use the full published head and a checkout containing the target revision.
Pass publisher invocation options with `--options FILE`. A configured
`review_requests` object returns the exact lists without GitHub access.
Two empty arrays disable automatic requests.

With a null override, discovery checks GitHub identities, pending requests
and previous reviews. It falls back to CODEOWNERS at the target, then the
ten most recent commits per path for up to ten changed files. Custom prompt
overrides and additions require native assessment. A blocked report cannot
be used for publication.

For managed selection, use `dk-workflows:dk-pr-approvers` with the canonical
PR, `inputs.head` and optional `inputs.publisher_options`. The controller
handles configured lists directly. Custom behavior or assignment instructions
trigger a private, read-only review of eligible candidates. The controller
checks the original native receipt and repeats discovery before returning the
selection. Custom results include the reasons, sources and receipt for the
caller. The standalone digest check below supports deterministic results only.

Discovery never sends requests. To use a complete selection in an authorized
standalone publisher request, include both returned arrays and
`selection_digest` in the original `request-review` payload alongside
`pr`, `head`, `base` and `target`. Use the same publisher options.
The publisher checks the selection again before dispatch. Explicitly chosen
recipients can be supplied directly without a selection digest. Both routes
require existing permission and identity checks. Pending operations reconcile
against their retained recipients, even when a reviewer has already responded.

## Review requests after a managed PR fix

A selected `dk-pr-publish` finalizer checks the fix workflow's
`permissions.request_review` and the service's `request_reviews` permission.
The original development input can further restrict publication with
`inputs.allow_review_requests: false`. To explicitly replace both recipient
lists, set `inputs.review_recipients` on the original development request.

```json
{"review_recipients":{"reviewers":["alice"],"team_reviewers":[]}}
```

Otherwise the publisher resolves its own `review_requests` setting, then
uses automatic discovery when that setting is null. Two empty lists skip
the action. The controller checks the published revision, current access
and the selection evidence before dispatch. Recovery checks the retained
intent and timeline before considering another selection. Changing the
settings cannot redirect a retained request.

## Standalone descriptions

Run the `dk-workflows:dk-pr-description` skill with a canonical open PR and
a checkout containing its current head and target. The native assignment
includes the published metadata, full UTF-8 diff, commit series, template
from the target and effective drafting options. Use `template` for a specific
repository-relative path. Automatic discovery searches common Markdown
filenames under `.github`, the root and `docs`. Symlinks and missing explicit
templates block drafting.

The feedback finalizer and its independent verifier receive the same
template, commit evidence, field guide and decision conventions as a
standalone draft. The configured decision heading and language review
limit travel with that evidence. During recovery the controller recognizes
its own verified edit by matching the recorded fields and publication
receipt. Other changes require a fresh assessment.

Review the returned `fields` privately. The workflow checks enabled fields
and protects published Decisions and unrelated Markdown sections, including collapsed history. Both hash and
underlined headings bound sections. Headings inside example fences, raw
HTML blocks, lists or quotes do not create document sections. Ambiguous
decision headings and unclosed examples block automated body edits. Use the decision workflow for revisions to settled decisions.
For an authorized standalone `edit-pr`, include `description_context` from
the draft alongside the exact reviewed fields and revision pins. This
detects title or body edits made between drafting and dispatch. Existing
manual edit requests can still supply exact fields directly.

## Split an existing PR

Use `dk-workflows pr partition --pr URL --directory CHECKOUT` to inspect the
published source, target, full series, discussion and saved policies. Keep
the output private. The default size threshold is 1,000 added lines in the
final diff. Splitting related work and moving unrelated work have separate
modes. Per-PR opt-outs and individual declines apply independently.

Supply `--input FILE` for a proposal. Include the returned `context`,
a `reason`, and `behavior` set to `retain`, `split_related` or
`evacuate_unrelated`. For conditional instructions, include `application`
explaining their effect. For a split, supply `parts` in dependency order.
Each entry names a `branch`, `base` branch and full `head` commit in the
local object database. Include the boundary's `reason`, `ownership` and
`validation` evidence. For named tests, provide a validation object with the
tested `head`, `tree`, `command` and original text `output`. Use complete
Go test JSON, JUnit XML, pytest or Jest reports up to 128 KiB. Reports
must match the proposed commit and tree and contain passing named tests.
A skipped, failed or incomplete result blocks this form of validation.
The command is recorded as text and never executed.

The planner independently rebuilds each tree from the original changes
and its dependency using a private index. Inspect `checks` for each
branch's replay result, named tests and report digest. A text-only
`validation` remains a `caller_note`. A parsed `caller_report` establishes
what the supplied output says. Only the caller can attest that the stated
command produced it on the named revision. Review actual results before
approving publication. New cleanup receipts retain these checks across
reconciliation. Older receipts may omit them.

The native `dk-pr-split` assessment receives this snapshot and proposes
boundaries. To build candidate commits, use `pr prepare-partition` with
the same arguments and supply each part's `paths` and commit `message` in
place of its `head`. The command writes unreferenced objects using a private
index. Multiple authors or existing trailers require separately prepared
commits. Test the returned commits, add the results to the proposal and
run `pr partition` again to verify it.

Prepare each new draft as a single commit based on the current default
target or a preceding draft head. Include its exact `title` and `body`
linking to the original PR. The last entry is the original branch with a
single cleanup commit on top of the exact published head. The planner
requires a current default target, complete history, and disjoint changes
by path. It checks every changed blob and file mode. Overlapping paths
require a different boundary. The plan grants no write permission.

For direct publication, run the standalone publisher with an explicitly
approved `partition-pr` payload containing the original `pr`, `head`,
`base` SHA (`base_sha` in the snapshot), `target`, exact `proposal`,
`plan_digest` from the plan's `digest` and `authorize_partition: true`.
Plan with saved settings for this route. Only the authenticated author's
own same-repository PR is supported. The publisher checks push and draft
permissions, stores a recovery ref, creates new branches with absent-ref
leases and verifies each draft before pushing the source cleanup under
its original lease. Use the original run for recovery. A missing original
write receipt stops progress even if a similar branch or PR exists.
Recovery rechecks the local recovery ref, remote draft tips and draft
metadata even after the source cleanup push. Investigate any drift
before resuming the original run.
Request reviews on each resulting PR at its own published head.

To decline only this proposal, use the configuration workflow's
`pr-partition` domain at scope `pr` with action `decline`, the returned
`action_id`, its `behavior`, the decision `reason` and the exact `source`.
Repeating the same decision preserves one record.

## Approvals and merges

Explicit approval requires the saved incoming-review permissions for posting
and approval. The standalone publisher checks the same current clean review
and independent native verification as a merge. Configure at least one
reviewer in the reviewer stage. The default simplification overlay alone
cannot establish coverage. Use a clean checkout of the published non-draft
head. A PR author cannot approve their own change.

After an uncertain response, resume the original request. Approval recovery
checks the exact account, event, head, body and inline identities. A dismissed
review cannot be replaced by a later approval. Merge recovery requires the
original actor's merge on the target branch and the expected parents for
the selected method. Current target advancement is accepted only with a
verified ancestry comparison. Neither operation resends a pending write.

## Incoming finding delivery

An admitted incoming review with a selected posting stage can deliver
confirmed findings under its current permissions. Analysis-only runs
cannot dispatch. The managed verifier supplies a public explanation and
blocking classification for each new finding separately from its private
reasoning. A changed-line review groups new findings and eligible historical
findings. A previous open inline discussion uses its own reply route.
Recent, resolved and already covered requests are excluded.

If optional coverage is incomplete or any disposition remains uncertain,
the review uses COMMENT and omits the general summary. Missing required
coverage blocks delivery. A successful reviewer group can contain an
optional omission. The private posting result records this as `partial`
even when the remaining reviewers reported no findings. Approval and
merge are separate actions.

A successful thread reply changes the discussion. Refresh before any
remaining delivery. Resume the original run after an uncertain response
so the journal can reconcile the exact effect and return its operation
path. An unresolved effect blocks further dispatch.

### Service merge gates

Polled PR jobs run automatic delivery after a successful top-level plan.
The saved owning workflow must enable `permissions.merge_pr.enabled`.
With `repository_default` the controller uses the saved workflow method,
subject to repository support. An explicit operator method must agree.
The bundled automatic workflow supports merge and squash. Explicit requests
can also select rebase. Rebase recovery checks a linear chain of at most 250
commits, the original target and the exact synthetic merge tree.

The service refreshes [active branch rules](https://docs.github.com/en/rest/repos/rules#get-rules-for-a-branch),
classic protection, current reviews, contributor permissions, unresolved
threads, the target CODEOWNERS file and CI attempts. Owner mode requires
a current independent approval from a global individual owner. More complex
ownership rules block that route. Repository rules mode retains required
approvals and GitHub enforcement. Incoming approval requires both service
and review workflow grants. The App never supplies its own owner approval.

PR head checks must pass. Checks on the synthetic merge are assessed
separately. The service uses the [GitHub merge queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)
when configured with the authorized method. The journal binds enqueue
to the exact head and native queue entry. Queue progress reports merge
group checks separately. Enqueue alone never establishes a completed merge.
A missing or replaced entry requires reconciliation. Automatic re-enqueue
of the same revision is blocked. Ordinary service merges also stop on
release branches and release-sensitive C++ and C# version changes.

## Uncertain review requests

Use the original operation path reported by the journal. Inspection reads
GitHub and retains one private snapshot of current recipients, matching
timeline events and submitted reviews. These records cannot establish which
request was delivered.

```sh
dk-workflows publication inspect-review-request --operation "$operation"
dk-workflows publication dispose-review-request --operation "$operation" --input decision.json
dk-workflows publication reconcile-review-request --operation "$operation"
```

For disposition, create a decision file with the returned fingerprint and
your own reason for accepting the uncertainty.

```json
{"decision":"no_resend","reason":"The team confirmed that it has assigned a reviewer.","observation":"<fingerprint>"}
```

The original operation stays pending and delivery stays unknown. A disposition
never authorizes another request. Replies remain possible. Other publications
require a current decision at preparation and dispatch. If the PR head,
recipients or relevant history change, inspect and reassess again.

## Inspecting PR size settings

```sh
dk-workflows pr size --scope effective --target origin/main --head HEAD
dk-workflows pr size --scope repo
```

Effective settings include user, upstream, repository and skill configuration.
The report includes per-setting provenance and a fingerprint of checked files,
including inherited files whose settings are overridden. Select `user`,
`upstream` or `repo` to inspect a single saved layer over defaults.
Supplying both revisions adds the final diff's added-line count and resolved
commit IDs. Omit both for settings alone.

Use `dk-workflows pr partition-policy --pr "$url"` to inspect the active
decision, the original instruction source, history and proposal declines.
A decline blocks the matching behavior and action ID. It changes the audit
record revision while preserving the governing policy fingerprint for other
candidates. Changing the active decision requires a fresh assessment.
Older plans that included the entire file revision still require that
original revision.

## Reconciling PR decisions

With a PR subject, `dk-pr-decisions` reads the configured section, PR metadata,
comments, reviews and threads. The native reviewer receives the original
instructions and supplied prior context. Each choice records a scope, a
disposition and verbatim quotations keyed to the captured discussion or
assignment. A quotation proves the words appeared in that source. The reviewer
still needs to establish authority and interpret conditions and exceptions.

Language review stops at the first unchanged pass or the configured limit.
The controller checks original receipts and reads the PR again before
acceptance. Changed evidence requires a refresh. Open questions block completion.
These reports stay private. Reconciliation alone never edits the PR.

To prepare a Decisions edit, supply `inputs.public_decisions` as an array of
exact entries from the private `pr_decisions` result. Select only public
settled or conditional agreements. Each source must refer to the PR or its
discussion. A private assignment cannot serve as a publication source.
Reconciliation checks the selected entries against its current result.
The proposal appends before any nested headings, preserving existing entries.
Setting `inputs.authorize_decision_rewrite` to true replaces the entire section
content, including its subsections.

Review the complete `proposed_publication` for meaning, conditions and privacy
before supplying it unchanged as `inputs.publication` on a separate explicit
`dk-pr-publish` run. The publisher reconstructs the edit from current sources,
checks the discussion digest and PR metadata, and uses the normal edit journal.
Only the body field goes to GitHub. Resume the same publication run after an
uncertain response so the journal can check whether the edit was applied.

In a fix plan, a completed Decisions stage supplies `pr_decision_handoff`
to subsequent native tasks, including feedback assessors, verifiers and
finalizers. It contains scoped choices, original instructions and evidence
references. Narrow input selectors retain this field. A caller cannot supply
it. Tasks running in parallel with Decisions see only earlier evidence.
Open questions remain blocking for dependent work even if the Decisions
stage itself was marked optional.

The fix coordinator checks constraints before comparisons, implementation,
feedback assessment and confirmed finding repairs. It reconciles the result
of a configured alternatives comparison before the remaining tasks.
Pure CI observation and routing retain their independent admission paths.
These read-only checks run even when the plan omits Decisions. They leave
the configured task list and publication permissions unchanged. The native
assessment keeps the full snapshot and receipt. Later tasks consume its
assignment and scoped, quoted decisions so that a new head alone does not
invalidate unrelated work.

Before asking about a conflict, a managed reconciliation looks for earlier
user directions in successful interactive Decisions, fix or iteration runs
on the same PR. Each retained quotation must come from the original accepted
request and a completed native assessment that cited at least one unchanged
public source. The assessment receives the quoted direction, public citations
and original task reference. It must still check applicability and follow
newer direct instructions. Historical evidence grants no action permissions.
Private quotations cannot serve as publication sources. A changed source,
a different PR or an unresolved earlier report makes the quotation ineligible.

### Answering a decision question

A blocked managed run exposes `pr_decision_questions` in its private status.
For the relevant stage, read all listed questions. Call `answer_workflow`
with the run ID, the exact `question` and `governing` values, the original
user statement in `statement` and its verbatim answer excerpt in
`interpretation`. Omit `permit`. The same answer is idempotent and a
different answer cannot overwrite it.

Call `resume_workflow` separately with the original ID and `retry:true`
for the blocked stage. The reviewer receives only the excerpt and questions.
The workflow checks the original native receipt and current evidence. A
changed PR or governing context requires fresh assessment and can prompt
another question. All prior action limits and permissions still apply.

An independent managed run can also consider the exact clarification excerpt
cited in a completed reconciliation. It checks the original question receipt,
the digest of the answer set supplied to the reviewer, the captured assignment
and the unchanged supporting public citations. It passes only the excerpt,
its question and references. A model summary cannot establish user direction.

## Create a draft from an existing branch

For an owned PR, start an explicit `dk-workflows:dk-pr-publish` workflow
with the source PR URL and the following `inputs.publication` fields.
Use `kind` of `create-draft-pr`, the same `pr` URL, and full source `head`,
`base` and `target` commit IDs. Supply the new draft's `title`, `body`,
`head_branch`, `branch_sha`, `base_branch` and `base_sha`. The head branch
must already exist in the same repository and differ from the source PR
branch. The base must be the current default branch.

The publisher checks current write access, `create_draft_prs` on the fix
workflow and, for service jobs, `create_prs`. An existing open PR from the
branch blocks creation. GitHub accepts branch names for this operation,
so concurrent branch changes remain possible. The journal rechecks both
tips and the returned draft. After a lost response, resume the same workflow.
Recovery requires a single new draft matching both repositories, branches,
commit IDs, author and text. An ambiguous result stays blocked.

## Publish a reviewed commit

Use an explicit `dk-workflows:dk-pr-publish` run for an owned, same-repository
PR. Supply its `pr`, reviewed `head`, `base` and `target` in
`inputs.publication` along with the following fields.

| Field | Required value |
| --- | --- |
| `kind` | `push` |
| `authorize_push` | `true` |
| `branch` | Exact branch name without the refs prefix |
| `commit`, `tree` | Full object IDs of the approved local commit and tree |
| `create_branch` | `false` to advance the PR branch, `true` for an absent branch |

The checkout comes from the workflow and the HTTPS destination comes from
the canonical repository. Use a direct Git configuration without URL
rewrites, automatic tag following or submodule recursion. Updates must
descend from the reviewed PR head. New branches must descend from the
current target. Git enforces the original expected tip or absence at push
time. The fix policy must permit `push_commits`.

Resume the same workflow to reconcile a lost result. The journal requires
the original Git response and checks the published branch again. A changed
tip blocks completion. An observed tip alone cannot prove who pushed it.

A single matching rejection in the original Git output can establish
`not_applied`. The workflow reports `fresh_preparation_required`. Fix the
cause and start a fresh reviewed request. Replaying the rejected operation
keeps its original status even after the branch changes. Conflicting
statuses, partial output, transport errors and timeouts remain uncertain.
