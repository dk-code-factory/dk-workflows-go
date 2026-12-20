# Development requests and issue alternatives

`dk-workflows develop --input request.json` and the plugin's `dk-develop` skill
accept a GitHub issue or a plain-language request before a PR exists. They use the
existing private `plugin-runs` envelope, E1 control and workflow IDs. The initial
controller retains the admission, then runs `dk-issue-alternatives` semantic
assignments through the normal native runtime. Go verifies purpose assessment,
every scoped whole-problem comparison, deterministic scoring and applicable
selection, native terminal receipts and required completion checklists before
the implementation boundary. With `managed_workspace: true`, Go then assigns
a managed implementation child with journaled source effects. After verified
implementation it assigns a read-only whole-series commit assessment and prepares
owned commits through Go. Original `development.initial_publication` authority
can then automatically publish the first branch, verify and retain its open draft
PR association, and continue its actual configured `dk-pr-iter` tasks and
finalizers under the same workflow identity; without it,
the controller reports the explicit `draft` blocker. See
[initial publication](initial-publication.md) and [commit preparation](commit-preparation.md)
for configuration, separate rewrite permission and interruption recovery. The
original `development.manage_readiness` switch independently authorizes
[managed PR readiness](development-readiness.md). Without an owned workspace it reports the
`implementation` blocker with `implementation_prerequisite_verified: true`.
See [implementation effects](implementation-effects.md) for exact tools and recovery.

Prepare the native runtime as described in the README, then supply `--runtime`
and `--model` to CLI `develop start` or `develop resume`; an explicit input
`agent.model` also works. The plugin uses its configured runtime/model. Without
a model, the CLI/plugin reports a `native-model` blocker and spends no provider
quota. `reuse_contract` must describe the external runtime/tools contract, and
the explicit model must remain stable for fresh-session reuse.

The issue-alternatives skill's saved assessment/evaluation/scoring/selection
settings and stage behaviors govern these assignments. The default selection
mode is `semi-manual`; manual mode requires a sourced human choice, and automatic
mode leaves uncertain choices blocked without prompting. A model cannot invent
a user source. Unresolved human selections appear privately in
`alternatives_questions` and the result's `question`. Use MCP `answer_workflow`
with the exact `id`, `question`, `governing`, original `statement` and an
`interpretation` naming one feasible option exactly, then `resume_workflow`.
Answering alone does not resume or authorize edits/publication. Original policy
questions and authority remain separate. Silence never settles an approach.

Each completed stage retains its immutable original/native receipt and ordinary
task checkpoint. Restart reuses valid evidence; an unavailable receipt,
unfinished checklist, failed or interrupted stage cannot release implementation.
Relevant issue title/body/criteria changes require explicit `--retry`
reassessment. Only affected stages and dependents consume retained retry
allowances; unrelated completed work and original admission bytes remain intact.
GitHub update timestamps alone do not change requirement identity. An earlier
settled choice cannot silently change: a differing new winner needs its own
current scoped human answer. Superseded requirement questions cannot authorize
the new comparison.

For examples that also authorize the draft and readiness transitions, see the
[managed development guide](development-workflow.md). The admission-only
request below uses the same input as MCP `start_workflow`:

```json
{
  "directory": "/absolute/checkout",
  "managed_workspace": true,
  "request": "Implement https://github.com/OWNER/REPO/issues/7. Ask before changing security behavior.",
  "development": {
    "admission_key": "parser-repair-2026-12-14",
    "issue": "https://github.com/OWNER/REPO/issues/7",
    "link_pr": true
  },
  "validation": {
    "broad_location": "ci",
    "constraints": ["no_local_broad"]
  }
}
```

The CLI defaults `skill` to `dk-workflows:dk-develop`; MCP requires it explicitly.
`dk-workflows-go:dk-develop` is the plugin alias. Forward the original request
verbatim. Omit `development.issue` for plain language; Go also extracts one
unambiguous canonical issue URL from the original request. An explicit issue must
belong to the checkout's original repository. Go fetches its actual identity,
title, body and update version through native `gh`; access or identity uncertainty
blocks admission. A plain request needs an identifiable Git checkout and works
offline. Multiple issue targets need an explicit `development.issue` selection.

Admission exposes `development` with source kind, repository/upstream, source
identity/version, exact source text and criteria with original line numbers.
Checklist items are deterministic candidates; when none exist the source text is
the criterion for later semantic interpretation. An empty issue body retains its
original empty value and uses the title as a sourced criterion. Issue bodies are
requirement evidence. Original user instructions and structured `decision_policies`
remain retained authority, with the existing sourced/strict policy rules. No
issue prose, checklist or model output grants editing or publication permission.
The request's selected validation profile and constraints survive restart.

The original `pr` stays empty. `development.link_pr` is opt-in permission for a
local association only; it grants no GitHub mutation, edit, push, draft or ready
permission. No develop-specific skill options are currently accepted. Existing
agent settings, structured inputs, reuse assertions, validation admission,
managed-workspace ownership and scoped policy gates retain their normal meaning.
A source-policy refresh failure or unresolved setup requirement is an inspectable
blocker, never empty successful setup.

The optional caller `admission_key` binds one intent in its physical checkout.
Keep it unchanged for that intent. Reusing it with different instructions or
permissions fails; a deliberately new request, including identical wording, uses
a new key. Exact normalized duplicate input with no key also reconciles to the
same original admission. This prevents an accidental duplicate after a lost
response without merging explicitly distinct keyed requests. The key is at most
128 bytes without NUL or line breaks.

After an uncertain admission response, inspect retained runs before any action:

```sh
dk-workflows develop list --directory /absolute/checkout --admission-key parser-repair-2026-12-14
dk-workflows develop status --id REQUEST_ID
dk-workflows develop resume --id REQUEST_ID
```

MCP uses `list_workflows`, `workflow_status`, `wait_workflow`, `resume_workflow` and
`cancel_workflow` with that same ID. Listing shows the newest 20 runs under the
existing interface. The optional MCP `admission_key` / CLI `--admission-key` filter
is applied before pagination. Every page returns `next_before`; when nonempty,
pass that value as MCP `before` / CLI `--before` with the same directory/key filters
to read the next page. This also recovers older unkeyed issue or plain requests.
The CLI returns only development runs from each generic page, so follow a nonempty
cursor even when that page's `runs` is empty. Creation time plus run ID fixes a
stable page order; newer admissions do not shift an existing cursor. An unavailable
or out-of-scope cursor is an error, never an empty success. Narrow the listing to
the checkout and retain the accepted ID. The CLI also exposes `develop wait` and `develop cancel`. Resume accepts only the retained
ID and explicit E1 retry/recovery flags; it cannot replace instructions, source,
permissions or consumed allowances. A fresh process reuses the immutable admission
instead of fetching a changed issue as a new original. The alternatives controller
consumes a fresh requirement reference before and after analysis while retaining
the original snapshot as history.

Preparation failures retain their admission ID in the error, with compact routing
metadata in the existing control record before fallible policy/workspace setup.
`develop list` and `develop status` expose missing-envelope preparations with
`admission_status` and `resumable: false`. Their original control/workspace/native
evidence remains in place. A known source/intent blocks its own replay while
unrelated requests can continue. Unknown-ID status, PR-link and resume calls
create no directories or ownership files. Existing-run operations open only the
retained ownership lock; missing ownership evidence fails without recreation.
An accepted envelope that is missing is never reconstructed from routing data.

Legacy records can use an existing fully validated workspace assignment to prove
the original source scope. A bare queued control with no admitted tasks cannot
distinguish failed preparation from a lost queued accepted request. Such scope
remains explicitly unknown; it may block admission until its original evidence
can be reconciled. Admitted, damaged, newer or foreign history is preserved rather
than reset, guessed or deleted. Use unfiltered listing when a legacy record's
original directory/key is unavailable; `status` with its retained ID reports the
reconciliation boundary. Routing evidence grants no continuation permission.

When an actual PR exists and the original local-link permission was explicit:

```sh
dk-workflows develop link --id REQUEST_ID --pr https://github.com/OWNER/REPO/pull/9
```

An originally originless plain request retains its original `path:` repository
identity. Its first actual-PR association additionally requires an explicit
canonical repository binding:

```sh
dk-workflows develop link --id REQUEST_ID --repository github.com/OWNER/REPO --pr https://github.com/OWNER/REPO/pull/9
```

MCP uses the same explicit `repository` field on `link_development_pr`. The original
`link_pr` permission is still required. Go verifies the actual PR against that
repository and requires the checkout to remain originless or to have an origin
matching the exact chosen binding. An unrelated origin or changed upstream blocks
association. The binding is retained once beside the actual PR; it changes no
original request/source/task identity or policy/validation subject. Replacement
requires a new authorized request. Resume validates both original and newly bound
setup scopes while preserving original authority; the binding alone grants no
semantic execution, editing or publication permission. Managed originless requests
validate repository identity against the immutable source checkout.

MCP exposes `link_development_pr` with `id`, `pr` and the optional binding
`repository`. Wait until the workflow owner
releases the run, then link. Go verifies current repository/upstream scope and the
actual open, unmerged PR and branch through the existing double-read lifecycle
observer. A whole-workflow stop, missing permission, repository change, unavailable
PR or conflicting replacement blocks association. Closed/merged PRs are never
reopened or replaced implicitly. GitHub reads have residual races; continuation
observes the linked lifecycle again, and historical link evidence grants no
current readiness.

Link comparison uses the existing canonical repository/PR identity. Accepted
case-equivalent host/owner/repository spellings, leading-zero PR numbers and the
accepted trailing slash reconcile to the same saved URL and receipt. Scope,
lifecycle, original authorization and replacement checks still apply.

Status exposes `development_pr` separately from the original input. Task IDs,
immutable outcome references, native evidence, retries, interrupted siblings and
existing PR manifests stay in place. Repeating the same verified link reconciles
a lost local-write response; it performs no GitHub mutation and creates no second
request. Ordinary fixtures use isolated Git checkouts, fake GitHub responses and
fresh CLI/MCP processes; they spend no provider quota and publish nothing.

The existing PR manifest links back to the original development request. Actual
PR ownership routing and implementation preparation consume its validated
alternatives evidence and choices, including an originless request's original
policy subject. They do not run another whole-problem comparison or treat the
historical choices as fresh implementation alignment, CI or publication permission.

Explicit native models can come from the transport, the original invocation, or
saved `dk-workflows:dk-issue-alternatives` agent settings. Saved agent settings use
the normal user, upstream, repository and invocation precedence. Resolving them
does not rewrite the original admitted agent controls; an entirely absent model
still blocks before native work.

After reassessment, Go compares the chosen material design with verified original
comparison evidence. A reused option ID cannot authorize a different design.
Changed designs need a sourced selection bound to the previous choice and original
proof. Source refresh with unchanged requirements retains this binding; an
unchanged applicable answer retains its original question and evidence.

Each scoped comparison defines its own option IDs. Go checks the chosen material
design across scopes, so incompatible approaches cannot share a verified
prerequisite by reusing a label. Identical designs may use different local labels.

After PR association, original decision gates and validation constraints remain
binding alongside the later PR request. Their original profiles, sourced answers
and path or task scopes keep their original control and repository identity.
Applicable original answers can be reused; an answer resolves meaning and grants
no source-write permission. Original CI restrictions and workflow stops also
apply to previously delivered write and validation tools. Unrelated scoped work
can continue.

A running linked-PR assignment stays bound to the alternatives proof and
requirements it consumed. If the original workflow settles a replacement proof,
old tools and results require refresh; they cannot silently switch to the new
choice. Fresh explicitly scoped work can use the replacement proof, and valid
completed work can still be reused. Original evidence and allowances remain.

A present damaged alternatives record, question collection or PR-origin reference
blocks affected work and preserves the original value for recovery. It is never
treated as a new request or an empty history. A prior valid read cannot authorize
a later write over damaged state. Ordinary first use and valid restart or link
retries remain supported.
