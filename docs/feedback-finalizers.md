# Feedback and selected finalizers

Managed associated development fixing collects inline threads, review bodies and
general PR comments. Each feedback source gets a stable managed assessment.
Actionable findings enter the existing focused repair, validation and current
review loop. Proposed answers need a separate native verification against the
source and current implementation. A verified `no_reply` disposition retains a
private source/reason assessment and leaves the discussion unanswered/unresolved.
A selected reply finalizer owns that choice even when an earlier address task
proposed an answer. Generated native leaves retain the selected skill boundary,
additional invocation instructions and resolved behavior. Complete behavior
replacement suppresses the replaced reply prompt; reply-scoped prerequisites
still apply, while repository wording instructions do not govern replies.

Each inline comment keeps its own database ID, source URL and author. The
thread root remains the routing parent for replies to later comments.
The assessor quotes the original wording before each supported answer and
bundles all answers for a single source. Go validates those excerpts and
adds an attribution heading only for review bodies and top-level comments.
A thread with an omitted answer stays open. Resolution follows successful
publication of the answers for every assessed comment in that thread.

Selected description, prose and commit assessments have their own current native
output and verification. Independent verifiers receive the producer's captured
invocation, effective options and resolved behavior matched to the original
fingerprint. They assess those requirements with a separate read-only role.
Mandatory current description metadata remains selected even with an explicit
input selector. Commit assessment includes the complete commit series,
including inherited commits. Decision finalizers use the repository-decision
controller and its current coverage; validation finalizers use real current
controller receipts. Missing or unsuccessful selected work keeps the PR draft.

The selected fixing publication stage publishes verified answers and description
fields through the existing journal. Reply permission, metadata-edit permission
and thread-resolution permission are checked separately. A thread can resolve
only after its exact verified inline answer is observed. Restart reconciles a
lost response without sending that reply again. A changed or unavailable answer
proof blocks publication; silence grants no permission.

By default every feedback assessment captures the whole source tree. An accepted
structured `inputs.feedback_bindings` can select narrower source dependencies:

```json
{
  "feedback_bindings": {
    "thread:PRRT_example": {"paths": ["internal/parser", "parser_test.go"]},
    "reviews:123": {"paths": ["docs"]}
  }
}
```

IDs come from the complete feedback collector. Scopes affect both native tools
and reuse; include every relevant source dependency. Another item's edit refreshes
only that item's assessment and its dependent verification. Relevant source,
configuration or selected-decision changes refresh the affected results under
the original consumed allowances. Native originals and valid siblings remain
retained. Unsupported scopes, uncertain native work or damaged evidence block
instead of resetting a budget. Feedback publication handoffs retain compact
proof references; original source items stay in their managed captures. A
verified historical reply can acquire a receipt for current prerequisites only
when the exact prior reply is observed. Compatible head/metadata movement does
not renew its send allowance, and an absent completed reply blocks resend.

Offline fixtures exercise real managed source edits, local Git commits/pushes,
complete fake GitHub conversation reads and real publication-journal execution.
They do not spend provider quota or establish live-provider verification.
The [standalone publisher](pr-publication.md) accepts an explicit action through
its own retained authorization. The opt-in
[readiness controller](development-readiness.md) checks selected finalizer
evidence for the current published head before it marks the PR ready.

The fix controller also observes relevant conversation and decision-catalogue
changes at its round boundary. Its own metadata/reply effects can change the PR
proof consumed by existing decision maintenance. That stable maintenance task
can refresh only the changed PR-source evidence under the original owning fix
allowances. Changed semantic instructions, policy, setup or execution controls
block. The controller rechecks affected work before accepting the iteration;
this is bounded convergence, not a new workflow or a renewed budget.

## Inspect and plan follow-ups

Run these commands in the checkout with the canonical PR URL in `PR`.

```sh
dk-workflows feedback inspect --pr "$PR"
dk-workflows feedback plan --pr "$PR" --input assessment.json
```

Both commands are read-only. Keep inspection results private because they
include journal paths. Inspection returns source references, finding IDs,
revision and commit evidence, and a context digest. Pass an input file
containing `{"full_commits":true}` to inspect complete PR membership.
The inspection lists same-host commit links in `linkedCommits` and shows
ancestry counts for candidates in the PR. A link alone cannot establish
the age of a request.

For planning, use the returned head and context. Independently verify each
finding on that head. For example, a request from an issue comment with no
equivalent open thread could have this assessment.

```json
{
  "head": "<current SHA>",
  "context": "<inspection digest>",
  "findings": [{
    "key": "bounds",
    "source": "issuecomment-3",
    "disposition": "confirmed",
    "evidence": "The empty input test reproduces an out-of-bounds read.",
    "requests": [{"reference": "issuecomment-3"}],
    "operations": [],
    "latestRequest": "issuecomment-3",
    "coverage": {
      "openThreads": [],
      "currentRequests": [],
      "evidence": "Checked every inline thread, review, comment and retained intent."
    },
    "correction": "Check the length before reading the first element.",
    "location": {"path": "reader.go", "line": 12, "side": "RIGHT"}
  }]
}
```

Include every equivalent substantive request and operation path. Select a
`findingId` for each multi-finding source. Name the latest substantive
request by its reference or operation path. The planner computes age from
commit ancestry and verified receipts. It gives pending recovery priority
over new requests. An unrelated pending reviewer invitation allows inline
replies. A new review requires the publisher to revalidate the recorded
no-resend decision against GitHub. An equivalent pending intent always
requires recovery. A resolved source or a disposition of `fixed`, `rejected`,
`uncertain`, `accepted` or `deferred` is excluded.

The planner uses the effective PR review permissions. It prefers an open
equivalent inline thread, including one on an outdated diff. A new review
candidate requires coverage evidence and a changed right-side line. If age
is unknown, an open thread or current request suppresses that fallback.
A change to the discussion, PR or journal invalidates the assessment.
The result grants no permission to publish.

Incoming review plans that collect the discussion before independent
verification use the same inspection and planning checks. The verifier
indicates whether each confirmed finding was reported previously and cites
its discussion evidence. Go binds the proposed follow-up to the verified
finding and location, rechecks the original discussion digest and applies
the parent review permissions. A missing inline comment in either API view
requires a fresh read. The resulting follow-ups remain private proposals.

## Reassessing a verified reply

Use these commands for an original verified reply with a retained structured
feedback source. A pending send still requires ordinary reconciliation.

```sh
dk-workflows publication inspect-reply --operation "$original"
dk-workflows publication dispose-reply --operation "$original" --input decision.json
dk-workflows publication reconcile-reply --operation "$original"
```

Inspection records the PR, actor, source, thread and reply evidence. Treat
`unavailable` as a limit on what the current identity can see. Conflicting
observations or lost source access block the decision. Keep the report private.

Use the inspected fingerprint and a reason in the decision file.

```json
{"decision":"replacement_required","reason":"The reviewer still needs the test results.","observation":"<fingerprint>"}
```

Use `no_replacement` when no further answer is needed. This is the only
decision allowed for a present original. A changed observation requires fresh
inspection and assessment.

To replace an answer, submit a new explicit `dk-pr-publish` request with the
current head, base and target, the same PR, kind, source and inline parent,
and the reviewed body. Set `replaces` to the original absolute operation
path, `reply_disposition` to the returned disposition ID and `authorization`
to a separate approval for that publication. The journal links one replacement
per decision. Resume that operation if interrupted. Reconciliation checks the
linked answer is still present and reports the original historical receipt.
Thread resolution still requires a live matching answer.

Managed publication checks earlier verified sends for the same structured
source before preparing an answer. A changed or unavailable reply blocks
a repeat send even if a fresh assessment produced a different proof.
For the original verified answer, resume the same workflow after recording
the disposition. It rechecks the observation and any linked replacement.
A reconciled decision contributes the operation and disposition references
without creating a new reply receipt or resolving the thread. A changed
source, stale assessment or missing replacement requires fresh inspection.

## Top-level conversation snapshots

Run `dk-workflows feedback conversation --repository github.com/OWNER/REPO --pr https://github.com/OWNER/REPO/pull/NUMBER --input request.json`.
Set `snapshot` in that JSON object to the complete thread snapshot or its
private `dk-pr-snapshot-v1` receipt. The PR number, URL, head, item count
and compact UTF-8 item digest must agree. The command reads all top-level
reviews and issue comments and checks the live head after each collection.
It requires two consecutive matching collections in at most three attempts.

Set `artifact` to true to receive a compact receipt and store the full snapshot
under private operations storage outside the checkout. Receipts bind the
subject, file size, content hash, counts and ordered source references.
The snapshot records an observation and grants no reply or resolution rights.

## Review thread snapshots

`dk-workflows feedback threads --pr URL` captures the full discussion and a
sorted view of unresolved inline threads. It checks the PR metadata, closing
issues and every thread and comment page twice. A third collection can
confirm a change between the first two observations. Supply a review or inline
comment link to select its thread references while retaining the full snapshot.
A numeric PR selector uses the specified repository or the current checkout.
Omit the selector to use the current branch's PR.

To keep the raw thread and conversation snapshots in private state, pass an
input file containing `{"artifact":true}`. For example, from a checkout with
an associated pull request, run the following in a private shell.

```sh
umask 077
work=$(mktemp -d)
printf '%s\n' '{"artifact":true}' > "$work/options.json"
dk-workflows feedback threads --input "$work/options.json" > "$work/threads.json"
jq '{snapshot: ., artifact: true}' "$work/threads.json" > "$work/request.json"
dk-workflows feedback conversation --pr "$(jq -r .pr "$work/threads.json")" --input "$work/request.json"
```

## Shared evidence

Use `feedback collect` with a canonical PR URL. The optional input object can
supply `threads` and `conversation` snapshots or receipts. The command collects
any missing snapshot. Set `instructions` to an array of file paths for private
copies. Relative paths use the requested checkout directory.

```sh
umask 077
work=$(mktemp -d)
printf '%s\n' '{"instructions":["AGENTS.md"]}' > "$work/input.json"
dk-workflows feedback collect --pr "$pr" --input "$work/input.json" > "$work/receipt.json"
jq '{handoff:.path,sha256,head,role:"feedback"}' "$work/receipt.json" > "$work/view.json"
dk-workflows feedback view --pr "$pr" --input "$work/view.json"
dk-workflows feedback verify --pr "$pr" --input "$work/view.json"
```

Both `feedback` and `decisions` views retain resolved discussion. The feedback
view adds unresolved thread IDs. Viewing checks the stored bytes and subject.
Verification also reads GitHub again and follows the original instruction
paths. Recollect and reassess when a check fails. Verification does not
authorize publication.

## Discussion stability

Managed feedback collection reads every REST comment and review page and
every GraphQL thread and nested comment page twice. A changed discussion,
duplicate identity within a listing, incomplete page, changed description or
changed PR identity invalidates the observation. This costs an additional
read of each page. Refresh before using a changed discussion. The private
report retains the PR description separately from the discussion fingerprint
so decisions and deferred work remain available alongside participant and
thread context. A stable snapshot alone creates no reply obligation.

### Multiple participants in one inline comment

New managed inline answers include a private `requests` array. Give each
distinct request's exact `excerpt`, intended `participant` (`author` or
`peer`) and a `reason`. Keep excerpts non-overlapping and in source order.
For every author request, quote its excerpt and give an answer in that order.
Bundle these pairs into one reply. A peer question stays out of the public
answer and keeps the thread open even if the author has answered every
request directed to them. Peer-only comments use `no_reply`. Older retained
assignments keep their original response contract.

### Additional checks on a managed fix

Set `additional_validation_commands` on a feedback-address task in the
owning fix plan. Each item must match one permitted project recipe's
complete argument array. For example, a local Go checkout can add

```json
{"additional_validation_commands":[["go","vet","-mod=readonly","-p=1","./..."]]}
```

The controller keeps the selected baseline checks, then adds distinct
operations in configuration order. It runs them through the validation
broker before feedback assessment and rechecks candidate evidence before
publication. Service runs use the client profile's isolated recipes.
A CI-only profile, an ambiguous match, extra flags, a shell wrapper or an
unregistered program blocks the round. No command string is interpreted.
