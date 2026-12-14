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
relevant; a model cannot classify its way out of a binding gate. No policy
supplies action permission.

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
is idempotent; replacing it is not supported. The answer does not start work or
approve edits/publication. Explicit `resume_workflow` continues the original
request and allowances; the clarified gate remains binding.

A policy with `stop_workflow:true` requires an unambiguous original-request source
and no scoped trigger. It stops every new task. A normal scoped question does not
become a whole-workflow stop. Restart never removes the original constraint.

Existing unmanaged file-write tools and source-writing validation recipes refuse
affected effects before execution, including logical/physical aliases and changed
preference scope. Reads, read-only validation and unrelated authorized effects
remain available. Full edit/commit/push/readiness permission enforcement is E5.2;
complete private reporting/answer/resume UX is E5.3. A clarified gate cannot enable
these unfinished paths. Missing/corrupt retained state remains blocked with
original outcomes and budgets preserved; submit a new explicitly authorized
request when a new policy contract is needed.
