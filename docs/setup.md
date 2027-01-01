# Repository setup and configuration admission

For a first managed Go change in local or CI mode, see the
[managed development guide](development-workflow.md).

`dk-workflows setup --directory CHECKOUT` and MCP `inspect_setup` read a live
inventory without creating or repairing private state. Repository and upstream
identities resolve as for `config`; explicit `--repository`/`--upstream` remain
available. `dk-repo-onboard` returns a reference inventory through `start_workflow`,
with original source/scope revision references and observed requirement status.
Use `setup`/`inspect_setup` to expand current text and effective values.
For damaged settings, use `setup`/`inspect_setup` directly: workflow acceptance
itself correctly refuses an invalid validation profile.

The inventory contains:

- User, upstream and repository scope paths, availability, raw revision hashes,
  selected configured skills and effective values/provenance; existing domain
  commit, size and completion settings retain their original paths.
- The current repository source policy, discovered guidance, selection, original
  text, path, documented-directory boundary, content hash and read failures.
  Nested AGENTS/CLAUDE guidance is scoped to its directory. Other source text keeps
  its documented conditions; deterministic discovery does not interpret prose or
  claim that every sentence is a binding rule.
- Effective validation location and constraints, explicitly selected Go tests,
  and discovered manifests, Make/Just files and GitHub CI workflow text. Discovered
  commands are evidence; only the existing validation broker admits execution.
- Manifest-indicated executable prerequisites, explicitly configured environment
  requirements and integrations, and unresolved requirements with affected skills.
  PATH presence does not prove a suitable version, authentication or connector
  health. Original manifests retain version and command evidence for inspection.

Missing, malformed, newer or unreadable evidence is reported explicitly. An invalid
scope has no effective empty replacement. Other readable scopes and guidance stay
inspectable. Inventory completion means the described deterministic reads succeeded;
it grants no readiness, write permission, CI waiver or semantic conflict resolution.
Environment values are never included. Direct CLI `setup` and MCP `inspect_setup`
expand evidence transiently and do not save a report. The onboarding workflow's
compact reference outcome is retained under
`XDG_STATE_HOME/dk-workflows/v2/plugin-runs/<id>/run.json` and the same run's
`outcomes/<digest>.json`, with control references in `control.json`. It contains
no guidance text, manifest text or effective-settings copies.
Managed task input snapshots under
`XDG_STATE_HOME/dk-workflows/v2/<subject-digest>/inputs/<digest>.json` retain consumed
source/path/hash references. The SDK
reloads and verifies live selected text for its actual assignment; that text is
not copied into Go-owned setup/input records. Original model results/native receipts
retain their existing contract and may contain the model's own quoted evidence.
Provider-internal storage is outside this Go-owned retention boundary.

## Guidance selection and freshness

Default selection is `{"mode":"all","include":[],"exclude":[]}`; inspection
never saves a default. Automation and contributor guidance is discovered throughout
the checkout, including ignored files. Discovery is bounded to 100,000 entries;
individual text sources are limited to 1 MiB. Exceeded/unreadable traversal is an
explicit gap. Git administrative directories are excluded.

Automatic discovery uses instruction names and document formats. Conventional
extensionless `CONTRIBUTING`, `DEVELOPMENT`, `DEVELOPING` and `HACKING` files,
and their delimited prose variants, are contributor guidance. Contributor
documentation trees select prose formats such as Markdown, reStructuredText,
AsciiDoc, plain text and HTML, plus conventional extensionless `README` files.
Automation names retain their rules, including `.cursorrules` and Cursor `.mdc`
documents. Ordinary images, archives and code samples are not instruction sources
merely because their directory or filename starts with a contributor term.
Recognized sources still undergo strict text and file-safety checks. Exact
explicit includes can select other paths; malformed, missing, oversized or unsafe
selected sources remain blockers.

Explicit source overrides reuse the existing private file:

```
XDG_CONFIG_HOME/dk-workflows/v2/repositories/<identity-sha256-first24>-instructions.json
```

Its unchanged envelope is `{"version":1,"repository":"HOST/OWNER/REPO","policy":...}`.
All three exact fields are required. Missing or unknown fields are malformed;
only an explicitly present `policy: null` is the legacy reset marker.
`policy` has `mode` (`all`, `human`, `custom`), `include` and `exclude`; exact paths
are relative to the Git root. `human` selects contributor guidance, `custom` only
includes explicit paths, includes add to mode selection and exclusions win,
including resolved aliases. Lists must be disjoint and unique. A legacy null
policy restores the default without migration. This choice is repository-specific;
user/upstream settings cannot inherit it into another repository.

Unsafe source symlinks and missing explicit sources cannot become governing text.
Host instructions retain their priority. Ancestor AGENTS.md files are reported
separately with live content hashes; this is not exhaustive host discovery and
cannot unload already-loaded host context. Selected original text reaches actual
SDK assignments. Capture and acceptance re-read selected inputs. Source bindings retain logical paths and use the existing bounded physical-route
resolver, including supported file/directory aliases. They exclude unrelated nested
directory guidance, and excluded sources do not affect
governing fingerprints. Empty default guidance preserves legacy capture inputs.
Feedback replies retain their separate repository-instruction boundary.

## Sourced admission

Use `config --input REQUEST.json` with `action: "admit"`, or invoke `dk-config`
through `start_workflow` with the same structured `inputs`. For workflows,
`admission.request` must equal the exact original workflow request. No model tool
can grant itself this configuration operation.

```json
{
  "action": "admit",
  "admission": {
    "id": "ci-profile-1",
    "domain": "settings",
    "scope": "github.com/owner/repo",
    "expected": "<current raw scope SHA-256 from setup>",
    "request": "Save CI validation for this repository",
    "source": "user:original-request",
    "quote": "Save CI validation",
    "patch": {"validation": {"broad_location": "ci"}}
  }
}
```

An empty scope selects user settings; other scopes must match the selected
repository/upstream context. `settings` uses existing scope files and schemas.
JSON decoding preserves integer precision and strict version identities. Newly
accepted plugin envelopes mark their exact-number representation; existing
envelopes retain their original decoding contract and are never silently migrated. Objects
merge by key and arrays replace. Null is a value, not a generic delete.
Unmentioned fields remain byte-value equivalent, including legacy aliases and
foreign extensions; the JSON file itself is canonically serialized by the existing
atomic writer. Effective precedence remains defaults → user → upstream → repository
→ invocation. Existing validation restrictions accumulate and accepted request
constraints/permissions remain binding through continuation.

`instruction-sources` selects the repository-only source-policy file. Its patch is
the complete original envelope above, with a null `policy` for explicit reset.
Unknown admission fields, invalid current records and unsupported versions fail
before replacement; no automatic migration or reset is performed.

The stable admission ID binds the exact request, source/quote, target, expected raw
revision and patch. A per-target lock serializes Go writers. Before replacement,
Go writes an immutable intent under the existing `configuration-history/admissions`
area. It retains the patch once, changed-value preimages and before/after hashes;
unrelated settings and full scope snapshots are not copied. A small applied receipt
binds the intent to its exact observed result. Existing legacy histories stay intact.
`action: "history"` with admission `id`, `scope` and `domain` reads that intent.

After interruption, repeat the exact admitted operation. An exact result hash is
recognized without another settings write; an exact original revision can complete
the pending replacement. Other current revisions remain untouched and require
reconciliation. An applied receipt never authorizes replay over subsequently changed
settings, even if they were restored to the original revision. Changed identities,
damaged intent/receipts and uncertain readback block recovery. External editors do
not share this lock: pre/post reads expose observed conflicts but cannot make writes
atomic with arbitrary outside writers. Do not automatically retry with a new ID.

This compact intent/history avoids repeated configuration interpretation and
uncertain replacement after restart. Its freshness boundary is the exact request,
original/result revisions and current authorization; it does not replace task
claims, immutable model results or budgets. Offline fixtures establish behavior;
no native API cost savings have been measured.

## Environment and integration requirements

Structured requirements use the existing extensible settings field:

```json
{
  "extensions": {
    "repository_setup": {
      "version": 1,
      "environment": [
        {"kind":"environment","name":"PROJECT_SDK_HOME","required":true,
         "skills":["example:integration-test"]}
      ],
      "integrations": [
        {"kind":"capability","name":"issue-tracker","required":true,
         "skills":["example:integration-test"]}
      ]
    }
  }
}
```

Kinds are `executable` (PATH name), `environment` (presence only), `file` (safe
repository-relative text), and `capability`. Omitted/empty `skills` applies to every
semantic leaf. Required unavailable entries block only affected skills. Manifest
prerequisites are observations; explicit required entries supply admission gates.
Setup capability records are inventory entries. For authenticated checks of a specific
provider, operation and scope, declare [integration requirements](integration-preflight.md)
on the invocation.
User/upstream/repository setup objects use existing merge/list replacement rules.

An externally reported failed guidance refresh can be retained as
`guidance_refresh: {"status":"failed","source":"original hook/index reference","error":"observed failure"}`
inside `repository_setup`. Native work stays blocked while this failure is retained;
missing/unreadable live selected sources also block independently. An explicit
sourced admission can set `guidance_refresh` to null after the external refresh is
resolved. Go does not execute arbitrary refresh commands, synthesize a success
receipt, or treat an index as a permission source.


Native admission and validation use a guidance/required-requirement projection,
without expanding dependency manifests or effective settings. One preparation or
refresh batch shares one fresh discovery snapshot across its accepted recipes;
there is no cross-command discovery cache. Each execution rechecks selected
sources, physical routes and affected prerequisites before and after its callback.
This includes failed callbacks: the original result and executor error remain
available, and any post-callback setup failure is joined with that error.
This bounds repository discovery by the batch rather than multiplying it by the
number of validation recipes. Deterministic work-count fixtures cover that bound,
not a timing or provider-cost claim.

Bindings retain the task working directory used by repository tools. Discovery
can inventory the enclosing Git root; guidance projection translates resolved
logical and physical paths into that inventory's coordinates. A command-local
ancestor index bounds projection work by path and scope depth, without comparing
every discovered guidance source with every expanded source path. Directory
probes are memoized within one projection. Unknown scope and an explicitly empty
scope retain their separate meanings.

Broker-only repository investigators keep their controller-selected isolated SDK
context. They check configuration and required capabilities without adopting
ambient repository guidance or resolving checkout source selections against the
isolated work directory. This boundary uses the trusted Go SDK context; a role
name or invocation option cannot select it. Normal workers still consume and
revalidate the selected custom guidance.

The investigator controller supplies a separate prerequisite checkout context.
Repository-relative file prerequisites resolve from its Git root while the native
session keeps its private empty directory and broker-only tools. Only compact
required-prerequisite observations enter the existing investigator capture, never
file text or a settings snapshot. Admission, acceptance and repeat reuse refresh
those observations under the existing cycle, budget and recovery gates; original
task identities, results and receipts stay retained.
Standalone MCP decision reads carry the repository and upstream already resolved
from the checkout or PR into that same prerequisite admission and capture. Only
missing SDK scopes are filled; supplied scopes, the loaded authority policy and
the shared native backend and capacity remain unchanged. Resolved upstream context
is transient and does not become catalog or settings state.

## Shared configuration history

Go supports the upstream 5.17.1 layout revision 1. The source inventory
checks the declared revision in `runtime/config_layout.json`. Candidate
reports flag a different layout and mark affected configuration and
preference entries pending until they are reviewed again.

Inspecting a fresh
installation creates no request history. The first settings write takes
`configuration-history.lock` in the task state directory before locking the
selected settings file. Existing Go admission and decision histories keep their
paths. Readers share the history lock and report contention during a write.

An active upstream upgrade blocks settings and preference operations. Reconcile
the named original request in the upstream configuration session before
resuming. A newer layout, conflicting upgrade owners, or missing lock for
upstream history requires restoring compatible state. Keep the original
requests and receipts. Go does not execute future layout migrations.

## Natural-language inspection and proposals

With MCP, send the original request to `start_workflow` for
`dk-workflows:dk-config` or `dk-workflows:dk-preferences` without an action.
For CLI `run`, set `inputs.action` to `request`. A known configuration target
such as `inputs.skill = "dk-workflows:dk-ci"` skips target selection.
Otherwise a native worker selects a bundled skill from the catalog. Go resolves
the effective settings and sources, or the visible preference catalog, before
the read-only native assessment. The assessment has no execution tools.
The settings controller uses the scoped `configuration-agent` prompt.
Saved instructions provide additional guidance. An explicit original user
request is required even when saved guidance is present.

An inspection returns the scoped evidence and summary. A clarification or
proposed change remains incomplete with `applied: false`. Go prepares a
schema-checked, revision-bound `admission` for skill options or one installed behavior role, or a preference
`proposal`. Use the original request and exact operation for structured
admission or preference commit. These proposals do not authorize changes.
For settings, approve and resume as described below. Preference writes
require a retained top-level preference workflow and its original native
receipts. Use the [preference commands](repository-guidance.md) with
`--request-id` and the reviewed proposal. Standalone inspection and
preview commands do not issue a workflow ID.

## Applying a reviewed settings proposal over MCP

For a blocked top-level `dk-config` request, review the full `admission` in
`result.report`, including the target scope and exact options or prompt edits. Inherited upstream settings
are read-only in this flow. Only after the
user explicitly approves that operation, call `answer_workflow` with the run
ID, the `question` and `governing` values from `configuration_question`,
the user's original `statement`, a verbatim excerpt as `interpretation`,
and `permit: true`. This saves the answer without changing settings.

Call `resume_workflow` with the same ID and `retry: true` to apply the
retained operation. Go verifies the original evidence and governing scopes,
then reconciles the admission journal. A changed scope requires a fresh
proposal. Repeating an identical answer before resume is safe. A replacement
answer, changed proposal or damaged receipt blocks application. Preference
changes continue to use the structured preference commit operation.

A behavior proposal changes one installed role using `override` or `append`.
Review the proposed text before approval. A single proposal cannot change
both role instructions and skill options. When a selected setting still
uses a legacy alternatives name, the proposal preserves its stored spelling.
If both names hold the same value, the edit keeps them synchronized.
Conflicting names require clarification before any change.

## Restoring inherited settings

Ask to reset all options of one skill or the instructions for one role in
the user or repository scope. Check the proposed admission before approval.
A reset has an empty `patch` and a `reset` object such as
`{"skill":"dk-workflows:dk-ci","target":"behavior","role":"failure-diagnosis"}`.
To remove that skill's local options, the object instead has
`"target":"options"` and omits `role`.

Removing a role restores inheritance for its override and append fields.
Saving a null field masks that field at the selected scope. A reset preserves
other roles, skill options outside the target, and unrelated JSON. The
admission journal retains the removed values and reconciles interrupted
writes before recording completion.

## Clarifying an ambiguous request

When the target, scope or preference is ambiguous, a blocked MCP request
can return `result.report.configuration_question` with
`purpose: "clarification"`. Ask the user the question in `summary`.
Call `answer_workflow` with the same run ID, exact `question` and
`governing` values, the original `statement`, and the relevant verbatim
excerpt in `interpretation`. Omit `permit`. A clarification cannot
authorize changes.

Resume the same ID with `retry: true`. Each answered question and excerpt
accompanies the original request on reassessment. The controller verifies
the saved outcomes and rechecks the current settings. Further questions
use new identifiers. Review any resulting proposal separately before
approving it.

## Applying changes across settings files

For example, ask `dk-config` to set a personal completion prompt and the
repository's PR size threshold together. Leave `inputs.skill` unset so the
controller can select the relevant settings. It inspects user, inherited
and repository values for the selected domains. A proposal lists each
operation under `admission.batch.operations`. Review the entire list before
using the same explicit approval and resume flow as for a single skill.

| Domain | Supported changes |
| --- | --- |
| `workflow` | Replaces the selected workflow configuration. Review the recorded changes, including removals. |
| `rules` | Replaces the saved rules object. |
| `drafting` | Replaces drafting roles and their validated invocations. |
| `completion` | Saves the exact prompt text. |
| `commit-policy` | Saves a literal prompt or provider invocation. |
| `pr-size` | Updates the supplied size settings, preserving other keys. |
| `ci-exceptions` | Adds a test or pipeline exception, removes an ID or resets a scope. |
| `pr-partition` | Enables or disables splitting, sets or clears instructions, or resets the policy while preserving the PR's decision history. |
| `instruction-sources` | Sets repository guidance selection or restores the default with a null policy. |

Each destination accepts one operation. Except for partition history and
instruction selection, a full reset removes that scope's file.
A PR size reset with a nonempty `keys` list removes only those keys.
Repository and user settings are writable. Upstream settings supply context.

Each file is replaced atomically. An interruption can leave some files
updated. Resume the same reviewed request to reconcile the journal.
Go checks every completed file and remaining input before continuing.
If the next file already contains the recorded result of an interrupted
write, Go records its completion without writing it again. Overlapping Go
settings changes wait for reconciliation. If a file has diverged, preserve
the history and inspect the conflicting change before proceeding.

## Earlier configuration decisions

When a natural-language proposal affects saved settings, Go reads relevant
applied upstream requests and completed Go admissions. It compares individual
fields, so replacing the CI timeout leaves a previously selected polling
interval in force. Personal decisions follow the user across repositories.
Repository decisions apply in that repository and when it is the selected
upstream.

If earlier choices exist, a read-only assessment must account for each one.
Conflicts require a sourced resolution or a clarification question. Review
the proposed relations in `admission.review` along with the changes.
Replacing or narrowing a decision retires it only in the same scope. A
repository exception keeps the broader personal choice in force.

A new relevant decision between review and application invalidates the
assessment even when the target file is unchanged. Start a fresh assessment
in that case. A write already in progress retains its original journal for
recovery.

## Checking layout ownership

Run `config --directory CHECKOUT --input REQUEST.json` with
`{"action":"upgrade-check"}` to check the installed layout. At the pinned
revision 1 baseline, both `upgrade-check` and `upgrade-start` return
`ready` without creating history when no reservation exists. The caller
cannot select a target revision. A waiting response identifies the existing
request. Reconcile upstream-owned reservations in their original session.

For a Go-owned reservation, use `upgrade-ownership` with its `id` only
in the private owning checkout. Keep the returned claim private.
`upgrade-bind` takes `id`, `claim_token` and the actual native `binding`.
A replacement requires `upgrade-recover` with `id`, `claim_token` and an
`evidence` object containing the exact binding, observed state and a
nonempty host evidence reference. A bound agent requires `terminated` or
`completed`. An unbound reservation requires a null binding and
`not_started`. Timeouts do not establish either condition. Recovery
rotates the claim and requires a new binding. Only an unwritten reservation
may be cancelled with `upgrade-cancel`, its current claim and a reason.

### Translating settings for a newer layout

Use the same checkout and request `id` throughout. `upgrade-sources`
returns the current candidates, original request references, historical
decisions and superseded fields. Read the original asks and clarifications
privately. Exclude superseded fields from the translation.

After binding, include the current `claim_token` in each mutation.
Send `upgrade-prepare` with the proposed settings `operations` array.
An empty array requests a review without changing settings. Resubmit with
the returned fingerprint inside `assessment`, a nonempty summary, all
reviewed decision keys, empty relations and an unresolved questions array.
Supply one `lineage` entry per candidate with request, decision, evidence,
disposition and targets. A translated decision names the resulting decision
IDs. Preserved and retired decisions have empty targets. Record each answer
with `upgrade-clarify` and its original `excerpt`, then prepare again.

Use `upgrade-apply` once all questions are resolved. Inspect
`upgrade-resume` after interruptions. For a partially written upgrade,
reassess with `operations` set to `"retained"` and the original lineage.
Restore changed inputs before continuing. Retrying a completed application
repairs missing Git history without replaying settings writes.

For a fork upgrade, use the contributor checkout, the head repository as
`--repository`, and the canonical base PR URL as `--pr`. The PR selects
the base repository for CI exceptions and the PR's own partition history.
Other repository settings stay with the head checkout. The base repository
supplies inherited settings. An explicit `--upstream` must agree with it.
When a newer layout requires migration, the CLI verifies the head repository
against GitHub and the checkout origin. Revision 1 checks remain offline.
A completed fork upgrade leaves the head repository's own CI settings
for a separate check without `--pr`.

The `instruction-sources` domain accepts only repository scope. A set
operation takes a policy with `mode` (`all`, `human` or `custom`), `include`
and `exclude` path lists. Reset saves the explicit null policy used by the
existing reader. A proposal checks the files selected by the new policy.
Changes to selected files require a fresh review. Source selection cannot
change instructions already loaded by the host.

### Reviewing preferences during an upgrade

A bound owner can request `upgrade-preferences` with the upgrade `id` and
`claim_token` to inspect the visible user and repository records. Include
`changes` with `upsert` and `remove` arrays to prepare a proposal against
that catalog revision. Pass the returned proposal to `upgrade-prepare` in
an operation with domain `preferences`, scope `catalog` and action `commit`.
The assessment covers each changed preference by ID and owner. The journal
retains changes without copying unrelated catalog entries. Ordinary edits
still require the explicit preference commit command.

For newer layouts, readers and writers check the receipts for the settings
they consume under the shared history lock. A completed workflow upgrade
alone does not cover a repository's PR size, commit policy, completion
prompt or CI exceptions. Use the owning checkout to upgrade missing scopes.

For historical repository settings, Go matches the final directory and
filename in the original readback receipt against known store locations.
It never opens the historical path. Moving the private data root preserves
ownership. If a receipt is missing or malformed, restore the original
history before starting an upgrade.

## Applying an approved configuration from the CLI

After answering the configuration question with explicit approval, save the
exact `result.report.admission` object in a private JSON file. Use the original
workflow ID and checkout.

```sh
dk-workflows config apply --request-id "$RUN_ID" --directory "$CHECKOUT" \
  --input "$PRIVATE_DIR/admission.json"
```

Include the original `--pr` for PR requests. Use the same `--provider`,
`--runtime` and `--model` settings as the plugin. The command compares the
whole proposal, including every operation in a batch, with the approved
workflow outcome. It resumes the original request, waits for its disposition
and reports failure if it did not succeed. The input file cannot grant
approval. Repeating the command rechecks retained evidence and reconciles
the same journal. Run it after the previous workflow owner releases the lock.

## Inspect private configuration history

Use `config history --repository github.com/o/r --domain completion --limit 20`
to list retained request IDs, statuses and private references. The optional
`--status` filter selects one state. Limits range from 1 to 100 and `more`
signals additional matches. Repository filters include shared user and catalog
operations. Private Git history determines the order of committed requests.
Unversioned admissions follow in stable filename order.

Use `config request-show --request-id ID --section ask` with an ID from this
listing. The default section is `status`. Other choices are `context`,
`operations`, `decisions`, `assessment` and `progress`. These sections can
include private settings and original user text. Ambiguous IDs block readback.
Use the scoped upgrade commands for sources and ownership. A configuration
history ID identifies the saved request. Applying a proposal requires the
original workflow ID.

## Interactive configuration requests from the CLI

Run `config request start --directory CHECKOUT --ask-file ASK.txt` to retain
the original UTF-8 request and run the configuration agent. Add `--skill`
for a specific target skill. Keep the returned workflow ID. Supply the same
checkout and PR context for subsequent commands. The original provider,
runtime and model flags are available on start and resume.

* `config request status --request-id ID` reads the workflow and its current
  result, including any configuration question.
* `config request answer --request-id ID --input ANSWER.json` records the
  original statement and interpretation against the exact question and
  governing digest. Use the MCP answer fields described above. Only an
  explicit approval uses `permit: true`. An answer alone changes no settings.
* `config request resume --request-id ID` continues the same workflow after
  clarification or approval. To check an approved admission file before
  continuing, use `config apply`.
* `config request cancel --request-id ID --reason TEXT` permanently cancels
  a blocked request. Repeating the same reason is safe. Cancellation cannot
  undo an applied operation.

These commands handle interactive requests. A service-owned run remains
under its original service policy.

To recover the workflow ID, use `config request list --directory CHECKOUT`.
Optional `--state blocked` and `--pr URL` filters apply before pagination.
Use `--limit` from 1 to 100 and pass the returned `next_before` as
`--before` with the same filters to continue. The list contains only
interactive configuration requests, ordered by creation time. Each row
reports the ID, recorded state, PR URL and timestamps. Listing does not
refresh a remote PR or change the workflow.

Use `config request status --request-id ID --section ask` with the same
checkout and PR to inspect the original text and clarification excerpts
privately. Other sections are `context`, `question` and `admission`. The
admission section wraps the proposal under `admission`. For `config apply`,
save only that inner object. The default status includes the workflow result.

### Authorize a settled change at start

Add `--apply-settled` to `config request start` only when the original ask
authorizes changing saved settings. The equivalent interactive MCP input is
`inputs.apply_settled: true`. Omit it to preview proposals before approval.
Service runs and managed workspaces cannot use this option.

An ambiguous request still returns a clarification question. Answer it with
the original user excerpt and resume the same workflow. Once the configuration
agent has resolved conflicts, the controller records the original start
authority against the exact proposed admission and resumes the usual checked
write. No separate approval answer is needed. An inspection remains read-only.

### Ask a read-only question

Use `config inspect --directory CHECKOUT --ask-file QUESTION.txt` for a
private explanation without creating a configuration workflow. Specify
`--skill dk-workflows:dk-ci` to inspect that skill's effective options and
sources. Alternatively, repeat `--section` to select effective domains, or
let the native worker select the target. Supply `--pr` for partition questions.
The provider and model flags follow the interactive CLI.

The fresh native assignment has no repository tools. It may explain the
snapshot or request clarification. A proposed write, unavailable provider
or change to the selected settings blocks completion. Ask a clarified
question in a new invocation. The provider's own runtime may retain its
normal execution logs.

A reviewed batch or layout translation may include `skill` and `behavior`
operations after inspecting the workflow store. Use the installed skill
identifier in `skill`. A `skill` set replaces the complete local options
object. A `behavior` set also needs a shipped `role` and updates only the
supplied `override` and `append` fields. Reset omits `value` and restores
inheritance for that skill's options or the selected role. Each scope has
one shared workflow file, so combine edits targeting that file before
submission. The journal records only changed workflow fields.

For a layout requiring an upgrade, `upgrade-check` reports a `fingerprint`
covering checkout identity, required scopes, current and inherited store
revisions, selected guidance, decision sources and dependencies. Supply it
to `upgrade-start` to require the same inputs at reservation. The reservation
retains this initial fingerprint. Later assessments still check their own
inputs and proposed operations. Reconcile any unfinished configuration
admission before upgrading. The installed baseline remains a no-op.

## Private onboarding report

Run `dk-workflows setup report --directory CHECKOUT --repository github.com/o/r`
for a fresh private report. Include `--upstream` for inherited settings, `--pr`
for partition choices and `--ask-file` for additional instructions. The command
reads the current inventory, configuration and applicable preferences. It saves
no source choice, workflow record or report. The default remains all sources.
Keep the output private.

When guidance exists, the selected Codex or Claude provider receives inspected
text, including excluded documents for evidence and known ancestor instructions.
The assignment has no repository tools. Check that this content may be shared
with the provider. SDK or provider logs can retain inputs. For local discovery
without a model use `setup`.

The report distinguishes selected rules, excluded evidence and host guidance.
Review each rule and fact against its cited path, line and quote. The controller
checks references and source coverage. Interpretation remains a model judgment.
Conflicts, missing settings, unreadable files or incomplete discovery can leave
`complete` false. Check `gaps` and `conflicts` before resuming. Changes during
inspection require a refresh. Every resumed workflow still checks live inputs
and its own permissions.
