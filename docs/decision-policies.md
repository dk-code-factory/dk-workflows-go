# Scoped human-decision policies

`start_workflow` accepts `decision_policies` in addition to the immutable original
`request`. Direct CLI `run` accepts the same field alongside `invocation`. The
controller admits restrictive gates, retains their sources and carries them to
child/native assignments. Settings precedence cannot replace an accepted gate.

```json
{
  "policies": [{
    "id": "auth-behavior",
    "source": {
      "kind": "request",
      "quote": "Ask before changing authentication behavior"
    },
    "instruction": "Ask before changing authentication behavior",
    "scope": {
      "paths": [{"kind": "directory", "path": "auth"}],
      "change_kinds": ["behavior"],
      "semantic": "authentication behavior"
    },
    "interpretation": "semantic",
    "evidence": "The exact user statement requires a human gate for authentication changes",
    "ambiguity": "Does authentication behavior include token parsing?"
  }]
}
```

The quote must occur in the retained original request. `interpretation` is
`structured` or `semantic`; semantic proposals need evidence explaining their
source. Interpretations cannot grant approval, confidence cannot waive a gate,
and unknown permission/authority fields are rejected. The API admits explicitly
supplied sourced interpretations; it does not automatically extract every policy
from arbitrary natural-language requests. Forward the user's original wording.

A source can instead be `{"kind":"preference","id":"PREF_ID","quote":"..."}`
or `{"kind":"decision","id":"DECISION_ID","quote":"..."}`. Existing stores
remain authoritative and unchanged. Preference include/exclude selectors,
implementation/review modes and conditions are preserved; interpretation cannot
narrow them. Caller-added task, change-kind and decision-exception restrictions
are rejected for preference sources. Older retained bindings keep their original
bytes and proofs; unsupported kind/exception restrictions cannot narrow their
preference applicability or waive a gate. These dimensions remain available for
original-request and decision policies. A conditional preference opens a
clarification when applicability is unresolved. Decision sources require confirmed commitments, valid independent
authority and intact original proofs. `scope.decision_exceptions` names existing
confirmed decision IDs; a reference requests a gate around an exception and does
not authorize that exception.
Decision sources and exception references use the effective repository-decision
authority for the explicit repository and upstream. Author/kind exclusions and
changes to that authority require reassessment at admission, reuse and write
checks; unrelated scoped work retains its original evidence.

Trigger dimensions combine with AND; selectors within a dimension combine with
OR. Supported selectors reuse preference file/directory/glob semantics. Exclusions
remove matching paths. `scope.tasks` can select exact task IDs or relative direct
slots such as `0`; only that original subtree shares the selected scope.
Controller routing and hoisted/shared reviewers retain trusted original-stage
references, so unrelated nested slots with the same number remain independent.
Finalizers have their own `/finalizers` subtree; body slot `0` does not select
finalizer slot `0` or its nested reviewers. `scope.modes` can select
`implementation` or `review`. Change kinds include `add`, `modify`, `delete`,
`rename`, `mode`, `refactor`, `behavior`, `dependency`, `configuration`,
`documentation` and `test`. Missing semantic/change-kind facts remain potentially
relevant; a model cannot classify its way out of a binding gate. Exact structural
kind exclusions still apply alongside semantic conditions. A known add does not
match a modify-only trigger; mixed structural/semantic kind alternatives remain
conservative when their semantic alternative is unresolved. No policy supplies
action permission.

An ambiguous applicable policy pauses its task and dependents. Unrelated eligible
tasks continue. `workflow_status`/`wait_workflow` return private
`decision_policies.questions`. One question is retained for unchanged policy,
source scope and consumed semantic evidence, including across restarts. This
evidence uses the selected inputs after stage preparation, including refreshed
feedback, selected head/base/target pins and other selected named facts. It also
includes effective instructions/options/role/behavior, relevant selected
repository decisions and substantive dependency reports; incidental controller
transport/IDs do not distinguish equivalent work. An applicable
explicit answer is reused for equivalent sibling work. Changed selected bytes,
source identities or semantic inputs require fresh clarification; unrelated
catalog revisions leave existing answers valid. An older retained answer remains
intact when a new semantic evidence boundary requires fresh clarification.
Policy authority, current governing sources and whole-workflow stops are checked
before preparation. Ambiguity questions are retained after preparation and before
native admission, so an unprepared snapshot cannot answer for refreshed inputs.
After validation, the controller delivers only the applicable interpretation and
compact question/source evidence to the actual worker prompt. Original profile
and answer bytes stay retained. This private handoff binds the prepared semantic
assignment; serialized requests and input lookalikes cannot supply it. A changed
prepared assignment cannot use that delivery, and unrelated siblings receive no
answer history. The interpretation does not grant action permission.
Structured suggestion commits and finding dismissals also recheck this binding
at their existing publication authorization boundary. Reviewed change paths or
the current suggestion source determine scope; affected effects are withheld,
while unrelated authorized actions and read-only inspection remain available.

Status reads honor MCP call cancellation. A positive `wait_seconds` includes time
spent waiting for retained policy evidence; contention that exhausts that bound
returns an explicit error. Ordinary wait expiry returns the last fully validated
nonterminal observation, including when a poll reaches status entry at expiry;
caller cancellation and actual policy-evidence failure remain errors. With
`wait_seconds:0`, evidence is read without waiting
for its control lock. Unavailable or corrupt evidence never becomes an omitted
or empty policy set.

Submit the user's explicit excerpt with `answer_workflow`:

```json
{
  "id": "RETAINED_RUN_ID",
  "question": "EXACT_QUESTION_ID",
  "governing": "EXACT_GOVERNING_DIGEST",
  "statement": "Yes, authentication behavior includes parsing",
  "interpretation": "authentication behavior includes parsing"
}
```

The interpretation must quote the supplied explicit statement. Silence, unknown
questions and stale/mismatched bindings are rejected. Repeating the same answer
is idempotent; replacing it is not supported. A clarification answer does not start work or approve effects.
An action question has `purpose:"action"`: add `"permit":true` to explicitly
permit only its exact retained boundary/effect scope. Omitted/false permission
stays blocked. Clarification questions reject `permit:true`. Reusing an action
answer requires current bytes/modes, paths/routes, selected evidence and policy;
changed evidence creates a new scoped question while preserving the old answer. Explicit `resume_workflow` continues the original
request and allowances; the clarified gate remains binding.

A policy with `stop_workflow:true` requires an unambiguous original-request source
and no scoped trigger. It stops every new task. A normal scoped question does not
become a whole-workflow stop. Restart never removes the original constraint.

Enabled Runtime file writes and source-writing callbacks consume the shared
`policies.CheckAction` contract. Each action names `apply`, `stage`, `commit`,
`push`, `ready` or `publication`, exact before/after content hashes and modes, and
both rename endpoints. Call immediately before each actual effect using current
observed changes; preparation never grants a reusable execution capability.
`Runtime.CheckDecisionAction` supplies current consumed evidence and both original
and later policy authority. Managed edits, Git effects and
[readiness transitions](development-readiness.md) use this boundary under
their original scoped authority. Suggestion commit and push, finding dismissal
and fork-CI publication also use it. Raw standalone tools lack retained
permission authority and conservatively withhold matching effects.

Semantic conditions and repository-decision exceptions require an independent
read-only native assessment, not the editing worker's labels or input fields.
The Go controller uses `Runtime.AssessWrite` or `AssessDecisionAction` before
assigning effects, deriving exact proposed bytes and current scope itself. These
methods schedule a bounded semantic task through the existing engine, native
claims/allowances and original SDK receipts. The task receives verified governing
commitments and actual proposed content through its own input contract, while
preserving source selectors and projecting original inputs before delivery.
Explicitly empty original input selections do not discard controller fields. Candidates over 32 KiB require scope
subdivision; broker delivery/output limits remain binding. The editing worker
cannot invoke an assessment tool or provide its own exemption. Every gate use
validates the original receipt and exact action/evidence binding. Unknown,
unresolved, forged, missing, damaged and stale assessments stay blocked. A current
`not_applicable` assessment establishes only absence of a semantic trigger; it
cannot waive a deterministic path/change rule. An `applicable` assessment still
requires an explicit sourced human permit.

Source-writing callbacks declare an exact frozen `ValidationOperation.Changes`
plan. Their current before-state is verified before entry and observed after the
callback, including rename/delete/mode effects and newly expanded paths. Declared
endpoints and both rename paths must satisfy the assigned source scope and captured
tool allowlist, including physical aliases. The controller retains the immutable
declaration and observed routes, attaches logical aliases to each physical effect
for human-gate matching, and proves the actual physical file changes. Compatible
aliases can proceed with their exact sourced permit; route changes require fresh
evidence and applicable permission. Missing necessary parent directories
may be created with 0755 permissions; extra resources or changed existing parents
remain uncertain. Nested directory permissions and the source-root permission
marker participate in source-effect proof, including sticky, setgid and setuid
bits retained by the filesystem. These effect-only mode observations do not
replace historical receipts. Ordinary project captures retain legacy kind-only
directory records; full directory mode data is added only to effect proof. Missing
source plans remain unknown and restrictive even after a generic permit or a
semantic assessment. An explicit empty plan is distinct from an unknown plan;
pathless publication keeps its own action scope. The existing task execution
journal retains intent and receipts. Runtime workspace and PR lifecycle/permission
observations join source, index, profile and setup checks before the durable
terminal disposition, using a bounded context independent of cancellation.
Observed post-callback authority failure is retained as uncertainty.
Pending/uncertain effects block replay even if visible inputs
are later restored. Failed/partial effects and foreign bytes remain available for
reconciliation. The controller does not stash, reset or roll back foreign files or
index entries. Trusted tests/build scripts remain executable project code, not an
OS sandbox; ordinary selected tests and necessary compilation retain their own
validation admission.

Policy file, directory and glob selectors consume bounded current resource
identities as well as logical names. Equivalent aliases cannot bypass a gate on
the same physical resource; exclusions and each rename endpoint retain their
own association. The first controller observation stays in the existing policy
control, with a versioned expected-digest reference that rejects lost established
entries or maps before they can be reconstructed from current routes. Legitimate
pre-pin admission and complete legacy observations can initialize that reference
without replacing their accepted evidence. Exact action permits and independent
assessments bind the current resource evidence. Relevant policy-route movement requires refresh even after
fresh tool delivery; unrelated source work can continue. Metadata traversal uses
the existing node/depth bounds and the resource projection fits the existing
16 KiB governing-evidence bound. It grants no additional source-tool capability.

Reads and unrelated authorized effects remain available. The transport
records permits without resuming; explicit continuation preserves completed
siblings, identity and consumed budgets. Missing/corrupt retained state stays blocked with original outcomes
and budgets preserved; a new policy contract requires a separately authorized
request. Filesystem/GitHub observations do not claim atomicity with other writers.

## Private reports and continuation

`workflow_status`, `wait_workflow`, `list_workflows`, `answer_workflow` and
`resume_workflow` expose `decision_reports` for retained policy questions. Each
report identifies its stable question/governing identity, the proposed boundary,
the sourced rule, exact retained scope, consequences and available answers.
Reports are derived from existing questions in stable order. Polling, waiting,
restart and same-evidence continuation do not create a second report/question.
Answered and unanswered history remains visible when changed applicable evidence
requires another question. These reports are private caller output; they are never
GitHub comments, reviews, issues or other external messages.

An action's scope includes paths, aliases, rename endpoints, change kinds,
before/after content identities and modes, boundary and consumed evidence.
It separately pins versioned local source observations: logical/physical paths,
content hashes, ordinary modes and explicit absence, with at most 1024 distinct
endpoints. Go derives these facts from the current checkout; caller/model
observation fields cannot replace them. An explicit empty set differs from
unknown source scope. Missing, partial or newer established observations cannot
be repinned over accepted history. Retained CLI dispatch validates all routing
and question history first; original-answer availability is checked by selected
consumers. A known disjoint unavailable original is reported privately and does
not become a whole-workflow stop. Ambiguous or damaged routing blocks dispatch.
Question IDs bind that scope and governing policy. An answer cannot cover a
broader proposal, another boundary or changed relevant source, decision or
knowledge evidence. Unrelated eligible work and completed siblings retain their
own authority. An answered report is retained evidence, not proof that the
current action is allowed: each actual consumer checks original and current
authority again immediately before the effect.

Submit exact original user answer text, rather than a model's summary of it.
Accepted answers retain an immutable original in the existing private workflow
artifact directory and a content-bound reference in policy control. The report
returns that reference and exact accepted answer. New version1 controls retain
per-question digests plus a versioned count and digest of that complete map,
including the initial empty set. The seal and questions commit atomically in
the same policy-control record. Removing a question and its digest together,
even all entries, fails against the retained seal. Missing, partial, damaged
or unsupported version1 history/seals block consumption without reconstructing
permission, deleting history or renewing allowances. A missing/damaged answer original is
reported as `evidence-unavailable` and blocks its affected consumer; known disjoint
work remains eligible. If interrupted
between original persistence and acceptance, only the same explicit answer may
finish that acceptance; the uncommitted original alone grants no permission.
Identical accepted submissions reconcile their original reference even after an
effect changed the source; this never renews permission. Legacy embedded answers
remain readable and consumable under their original version0 admission without
migration. For filesystem actions, an exact existing version0 question or attributable
native assessment selects its original scope representation. New proposals keep
current observed-source scopes. This comparison does not backfill historical
observations or change the accepted scope, answer, native identity or allowances.
A first answer to an old action question checks current governing authority and
resource routes; apply effects also check local preimage bytes, full modes and
rename/add target absence where representable. Other boundaries can describe
remote or future effects, so their producers must revalidate fresh consumed
evidence and conditional effects at actual consumption. An answer alone releases
no effect. Unknown source plans remain restrictive; explicit empty plans remain
usable. Version1 records never select this legacy representation.
Legacy controls predate the aggregate seal and do not gain its
stronger paired-loss detection. A version1 admission cannot downgrade to legacy
or backfill a missing seal. The seal detects partial consistency loss; it does
not protect against coordinated rewriting of the entire private record.

Each statement is at most 4096 UTF-8 bytes and its interpretation must quote that
statement. Original JSON admission accounts for the encoded representation before
writing: control characters and Unicode escapes can expand these two excerpts.
Original persistence, reads and CLI input share a 64 KiB bound, which covers all
permitted excerpts plus their identities and scope digest. CLI and MCP answer
admission reject raw invalid UTF-8 and unpaired UTF-16 JSON escapes before decoding or deriving a
source hash. Valid literal/escaped U+FFFD and paired supplementary Unicode remain
valid source text. Invalid strings and oversized evidence are rejected before
creating an immutable original.

Answer admission shares the workflow ownership boundary with resume and rechecks
current governing authority under policy control. Action answers also check
the exact pinned source observations and selector routes. Intended effects can
describe future work or remote Git-blob identities; neither before nor after
effect contents substitute for the observed local source. Identical historical
submissions still recheck current governing authority, while retaining idempotence
after an accepted effect changes local source. Assignment and selected
decision/knowledge freshness remain mandatory at actual consumption. These are
finite observations; other filesystem writers can race them, so recording an
answer never creates a transferable execution capability.

Remote suggestion commits retain distinct commit/push questions before either
effect. Their intended before-state binds the reviewed remote Git blob; local
observations bind the unchanged checkout. The publication adapter still checks
live PR/source/tree/mode evidence and the original head before dispatch, sends
with `expectedHeadOid`, then verifies the exact observed commit and current
postconditions. The expected head advance is validated through that receipt,
not treated as a new permission question. Foreign head, source, target or other
authority changes still block dispatch or readiness and retain uncertain/applied
evidence without replay.

| Input | Authority |
| --- | --- |
| Clarification answer | Resolves only the exact interpretation; cannot set `permit:true`. |
| Action answer with `permit:true` | Permits only its exact retained action scope, subject to fresh checks and other permissions. |
| Semantic applicability assessment | Evidence about whether a rule applies; never human permission. |
| `resume_workflow` | Continues the accepted request with existing answers and budgets; does not answer a question. |
| `retry:true` | Requests a separately admitted bounded retry; does not permit an action. |
| `recover` | Must match retained recovery evidence; an arbitrary token cannot authorize replay. |
| Cancel | Persists a whole-workflow stop; answering alone cannot clear it. |

Cancellation is available while a retained request is blocked awaiting an answer,
including from a fresh session. It preserves questions, answers, completed results
and allowances. An explicit continuation is still required to leave that stop.

The development CLI provides the same transport with
`dk-workflows develop answer --id ID --input answer.json`. The file contains
`question`, `governing`, `statement`, `interpretation` and, for an action permit,
`permit:true`, as in the MCP example above. Answering does not start native work.
Use `develop resume --id ID` separately. CLI status/wait/list/resume return the
same private reports across processes. Managed commit, push, draft creation and
[readiness](development-readiness.md) consume current exact answers at their
own boundaries and still require the applicable original operation authority.
