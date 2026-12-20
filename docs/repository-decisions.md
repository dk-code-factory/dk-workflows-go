# Repository decisions

`dk-repo-decisions` records surprising constraints whose rationale explains an awkward implementation and identifies a concrete consequence of changing it. Routine patterns and generic advice are excluded by discovery instructions and independently assessed before retention as commitments. Code-only conclusions remain provisional. Confirmation needs a captured authoritative statement, an exact quotation checked against its bytes, and a separately retained verification receipt. Source creation/update dates never establish a decision date; explicit dated attestations are required.

State lives at `$XDG_STATE_HOME/dk-workflows/v2/repository-decisions/<repository-subject-digest>/`. Immutable catalog snapshots reference proof bytes by SHA-256. A locked atomic head update commits each revision. Repository subjects share state across checkouts and distinguish forks. New repository task subjects use the existing task/result/claim machinery without changing historical PR identities or hashes. Existing state is neither migrated nor reset.

## Entry points

Invoke `dk-workflows-go:dk-repo-decisions` through the plugin, or submit this request to `run --runtime /private/runtime --model EXPLICIT_MODEL --directory /checkout --input request.json`:

```json
{
  "id": "repository-bootstrap",
  "invocation": {"skill": "dk-workflows:dk-repo-decisions", "options": {}},
  "inputs": {"action": "bootstrap"}
}
```

Complete history and the live default-branch tip must be available locally at `origin/<default-branch>` or as a local branch. Shallow history or a stale local tip fails preflight and requires a fetch. GitHub reads require authenticated `gh`. Supported coding/review leaves automatically perform the prerequisite discovery and catch-up. Complete fix/review workflows still fail their existing preflight checks for other unported controllers.

`dk-pr-decisions` uses the same controller for later maintenance. It lists all PR pages, examines new/changed records and their complete nested conversations, keeps the current PR's unmerged choices in an overlay, and promotes merged overlays with merge-commit provenance and target-branch applicability. The first pinned tree establishes an ancestry baseline: bootstrap historians investigate earlier origins, while catch-up examines later merges and changed earlier discussions. Consumed discussions are revalidated before assignment and before accepting managed work. An edited statement opens targeted investigation; a missing source or API failure blocks dependent work. GitHub cannot prove that PR listing timestamps cover every edit/deletion on older discussions, so the catalog retains this gap instead of a completeness watermark.

The read interfaces share the same service:

| MCP / worker tool | CLI |
| --- | --- |
| `search_decisions` | `dk-workflows decisions search --directory /checkout --input query.json` |
| `get_decision` | `dk-workflows decisions get --directory /checkout --input handle.json` |
| `resolve_decision_context` | `dk-workflows decisions resolve --directory /checkout --input query.json` |

Read tools never launch bootstrap or alter decision scope. Standalone reads infer repository and upstream settings from the checkout; an optional `pr` selects the PR repository for searches and proof handles. Restricted worker reads use their controller’s repository, PR and authority context. Native semantic matching records ordinary private task receipts. CLI semantic matching additionally needs `--runtime` and an explicit `--model`; the plugin uses its configured runtime/model. Without a matcher, text/path/area search remains available and reports `semantic_complete:false` plus the coverage gap. Dependent work cannot accept an incomplete semantic selection.

```json
{
  "directory": "/checkout/scylla-rust-driver",
  "revision": "HEAD",
  "paths": ["scylla/src/policies/load_balancing/default.rs"],
  "query": "how linearizable SELECTs choose a coordinator"
}
```

Search unions path, area and text/semantic signals; `intersection:true` narrows them. Directory searches include ancestor and descendant selectors. Supply both `paths` and `old_paths` for renames. Runtime selection also obtains both move paths through Git diff and includes non-ignored untracked files when task paths are inferred. Every result states its status, match reasons, exclusions, uncertain conditions and proof handle. Related areas expand retrieval only.

Follow `continuation` with the same query. Cursors pin both catalog/area snapshot and query; changes require a new search. Semantic work runs in bounded shards and reports incompleteness on budget stops. An empty incomplete search does not establish that no applicable decision exists. `get` pages revision JSON and exact proof bytes as base64, with offsets, total lengths, hashes and source metadata. Responses are capped at 8 KB, including serialization overhead. Large selections return `requires_paging`; split the dependent task before assigning it.

## Scope and areas

Area catalogs have stable IDs, revisioned names/descriptions/boundaries, aliases, optional path anchors and related areas. Anchors identify likely locations rather than ownership. Updating a boundary marks affected decision scopes stale and preserves their original area revisions.

Each decision has a scope statement and alternative clauses:

```json
{
  "statement": "Tablet maintenance under src/net",
  "clauses": [{
    "paths": [{"kind": "directory", "path": "src/net"}],
    "areas": [{"id": "metadata.state-lifecycle", "revision": 1}],
    "conditions": ["tablet maintenance"],
    "exclusions": [{"kind": "file", "path": "src/net/bootstrap.go"}],
    "branches": ["main"]
  }]
}
```

Dimensions inside a clause combine with AND; clauses combine with OR. Path alternatives use the existing preference service's repository-relative file/directory/glob semantics. Directory matching respects path segments. Explicit `repository_wide:true` is available. Conditions and excluded conditions require task evaluations. `branches` and `versions` are exact applicability lists. Merged branch decisions also apply to descendants when the resolver verifies their merge-commit ancestry against the task revision. `area_assertions` records evaluated task behavior; an area search hit alone cannot establish applicability. Narrow scopes do not override broad decisions automatically.

Task inputs may provide `decision_scope` with paths, old paths, areas, area assertions, conditions, branch, version and a natural-language query. Applicable commitments, provisional constraints, exact scoped user resolutions, uncertainties and proof handles enter the assignment. Selection hashes cover the query and applicable projection, including empty results. Managed capture repeats selection before accepting a result; a relevant change preserves the unfinished recovery claim. Unrelated catalog revisions preserve reuse.

Automatic selection follows the resolved `implementation`, `coding`, or
`reviewer` responsibility role. Reviewer controllers assign `reviewer` to every
reviewer, including custom skills whose names do not mention review. Roles are
resolved before decision hooks and native startup; skill-name prefixes do not
decide whether an agent receives repository commitments.

## Discovery and recovery

Go inventories a pinned Git tree and records source intervals, exclusions, hashes and dispositions. Large files and large single lines are split by bytes. Area planning is paged. Fresh workers discover candidates, find origins, independently verify them, and reconcile bounded connected topics. New proof or supersession introduced during reconciliation requires a fresh independent assessment of that exact projection. Proof collectors privately capture individual GitHub sources and return handles before serializing model-visible pages. No unbounded conversation is handed to a worker.

Each native session runs in an isolated working directory with shell/native tools disabled and controller-provided evidence/decision tools only. Initial serialized context targets 48 KB; accumulated instructions, assignments, schemas, tool arguments and tool results cannot consume the 8 KB output reserve within the 60 KB ceiling. Oversized delivery cancels the session and preserves native accounting. Provider-internal context remains opaque. Semantic matching likewise fragments large scopes and uses fresh bounded sessions.

Claude area planning, interval discovery, maintenance and candidate assessment
phases use controller-owned SDK output schemas. The managed assignment captures the exact schema digest, and
the context budget includes the serialized schema. The private native receipt
retains both the original text and the SDK-validated structured value. Go uses
the structured value for these phases, applies the same 8 KiB acceptance limit,
and verifies the full receipt before reuse. The schema types the report and
its scope fields. Discovery carries material proof handles with each candidate
or boundary. Origins, verification and reconciliation carry exact source IDs and
optional typed question records. Verification retains its own verdict and
authority proof. Reconciliation retains explicit scoped replacement proof.
These reports use no separate findings or evidence lists in the native result. Repository proof and independent verification requirements
still apply. A missing or invalid structured result leaves the investigation
incomplete. Previously retained reports keep their original evidence contract.

Bootstrap completes only after all planned intervals, candidate assessments and required investigation questions have dispositions. Budget stops preserve incomplete coverage and pause dependent work. Completed phases reuse validated native receipts when an explicit model and unchanged inputs permit reuse. Unfinished claims require the existing explicit `--recover` mechanism; retries and cycle budgets are not reset. If accepted reconciliation changes the assessed decision or its proof set, Go records a new verification and reconciliation sequence. The new work counts against the investigation allowance in the current review cycle. The previous independent assessment and its receipt remain available in history. Older pending verification can receive this sequence only when the retained native reconciliation exactly establishes the recorded transition and the original verification has no active claim.

If the default branch advances during incomplete discovery, the workflow resumes the retained commit before catching up to the current tip. Reconciliation includes repository-wide, conditional and potentially overlapping glob scopes; path separation is used only when it proves topics disjoint. Path retrieval keeps constraints without path selectors for explicit behavior and condition evaluation.

Saved user answers bind to the question's governing decision projections and proof identities. Reverification dates and unrelated catalog changes preserve an answer. Changed governing evidence makes the answer stale and blocks dependent work until an explicit answer renews it; renewal appends history. Older answers without a governing binding remain retained but need renewal before reuse.

An unresolved material contradiction receives at most three fresh investigation rounds, then requires a user answer. Missing historical intent stays provisional. Capture the exact user statement with `decisions capture`, then use `decisions answer` with its source ID, question ID, exact `answer`, and explicit `scope`. The answer is retained privately and reused only for tasks fully covered by that scope and unchanged governing evidence. Original decisions remain available. `decisions area` and `decisions record` admit structured append-only revisions; changing confirmed intent/scope or retiring it requires authoritative revision evidence.

## Configuration

`dk-repo-decisions` options use the existing user/upstream/repository/invocation precedence:

```json
{
  "budget": 100,
  "sources": ["git", "github"],
  "authority": {
    "kinds": ["agreement", "maintainer", "user"],
    "authors": []
  }
}
```

`budget` bounds investigations in each controller pass. Source selections missing Git or GitHub fail the supported controller's preflight. Evidence collectors record GitHub numeric author provenance; owner/member associations or explicitly configured author IDs identify potential maintainer sources, but role alone cannot confirm a constraint. Independent verification still needs an exact explicit statement. Code/comment evidence cannot be upgraded by configuration.

`decisions configure` accepts `scope` (`user` or `repository`), `options`, and `expected` (the digest of the current raw scope; `{}` for absence). It preserves unrelated settings, checks the expected digest under a lock, saves an immutable preimage and atomically writes the admitted change. The same structured operation is available through `dk-config` with `action:set` and `skill:dk-workflows:dk-repo-decisions`. General natural-language configuration editing remains unported.

## Verification limits

Offline fixtures exercise path segments, overlaps, exclusions, renames, condition/branch/version evaluation, area boundaries, semantic fragments, pinned pagination, guessed dates, authority upgrades, proof edits, concurrent stores, fork isolation, interrupted discovery, new files, overlays, merged catch-up, old discussion edits/deletions, scoped answers, and selection changes during managed work. Native worker fixtures check isolation, byte admission, receipts and reuse.

On 2026-12-11, the read-only live GitHub fixture collected complete paginated evidence for Scylla PRs #937, #578, #1647, #1788, #2110 and #2160. Their proof indexes required 9, 2, 1, 7, 1 and 1 bounded pages respectively. This validates evidence collection/paging, not recovery or independent reconciliation of their design choices.

Full native Scylla discovery, independently discovered constraints and historical reconciliation have not been validated live: the default private runtime was absent in the implementation environment. No authentication was installed or copied.

The offline evidence component fixture exercises complete GitHub pagination,
source provenance and byte-preserving proof paging through an in-memory API:

```sh
go test -race -count=1 -run '^TestDiscussionEvidenceComponentPagesCompleteSources$' ./internal/decisions
```

Prepare and authenticate a private SDK runtime before a full bootstrap. Completed coverage means all planned sources were assessed; it does not promise exhaustive recovery of historical rationale.

## Typed repository and PR knowledge

The same private catalog also retains four evidence types: `validation-profile`,
`flaky-test`, `external-documentation` and `integration-capability`. They are
separate from decisions, governing instructions and action permissions. A flake
observation cannot waive a required check, a validation observation cannot select
an execution mode, a documentation page cannot supply instructions, and observed
connector availability cannot authorize its use. Existing decision confirmation,
source-authority policies, explicit user gates and validation profiles still own
those outcomes.

Capture original source bytes with `decisions capture`, then admit a structured
record with `decisions knowledge-record --repository HOST/OWNER/REPO --directory
/checkout --input record.json`. For example:

```json
{
  "knowledge": {
    "id": "linux-order-observation",
    "revision": 1,
    "kind": "flaky-test",
    "summary": "Observed intermittent TestOrder timeout",
    "scope": {
      "statement": "Ordering tests in internal/parser",
      "clauses": [{"paths": [{"kind": "directory", "path": "internal/parser"}]}]
    },
    "sources": ["captured-run-source"],
    "freshness": {
      "observed_at": "2026-12-14T12:00:00Z",
      "valid_until": "2026-12-21T12:00:00Z",
      "basis": "Captured test runs; recheck after this observation window"
    },
    "flake": {
      "test": "TestOrder",
      "environment": "Linux amd64, Go 1.22",
      "observation": "Timeout occurred in one of the captured runs"
    }
  }
}
```

Each record requires exactly one payload matching its kind:

| Kind | Payload | Required evidence fields |
| --- | --- | --- |
| `validation-profile` | `validation` | `profile`, `profile_digest` (SHA-256), `broad_location` (`ci` or `local`), nonempty `checks` |
| `flaky-test` | `flake` | `test`, `environment`, `observation` |
| `external-documentation` | `documentation` | HTTPS `url`, `version`, `content_digest` identifying a retained source's SHA-256 |
| `integration-capability` | `integration` | `capability`, `provider`, `availability` (`available`, `unavailable` or `unknown`) |

Documentation URLs must parse as absolute HTTPS URLs with a nonempty host and
no raw whitespace/control bytes. This admission check performs no remote fetch.

All types retain source identities, immutable append-only revisions, explicit
scope, observation/expiry times and a freshness basis. The optional top-level
`snapshot` is a compare-and-swap guard for admission. Revisions cannot change the
record kind or its overlay identity. `overlay_pr` restricts a record to that exact
repository PR, including direct proof reads; promotion to repository evidence is
an explicit new record. An optional `merge_commit` retains integration provenance
and uses the existing verified ancestry behavior for branch-scoped evidence.
Scope clauses, areas, exclusions, conditions and versions have the same semantics
as decisions. Directory queries keep conservative ancestor/descendant/glob overlap
without reviving false conditions or out-of-scope branches/versions. Only
non-excluded clauses contribute live area-boundary hashes; updates to areas in
definitively disjoint clauses preserve consumed freshness. Full immutable record
revisions and their original scopes remain retained. Evidence locations do not
become selectors. Verified integration ancestry is recomputed for each requested
revision, including repeated queries; an earlier ancestry observation cannot
remove the commit from its own refresh.

| MCP / restricted investigator tool | CLI subcommand under `decisions` |
| --- | --- |
| `search_knowledge` | `knowledge-search` |
| `get_knowledge` | `knowledge-get` |
| `resolve_knowledge_context` | `knowledge-resolve` |

Reads target scope using the same query fields as decision reads; natural-language
text does not narrow away potentially applicable evidence. Search is a scoped
index, with uncertainty retained. Follow `continuation` with the same query and PR
context. Index cursors pin catalog snapshots and queries. `get_knowledge` pages
revision JSON and original proof bytes as base64, with hashes/offsets, under the
8 KB response limit. A `knowledge:ID` proof handle is accepted by knowledge-get.
Search/get can inspect retained historical evidence; consumption additionally
requires a current observation window, intact original proofs and current source
provenance. Standalone resolution validates captured evidence; automatic leaf
admission also performs live revalidation of consumed Git/GitHub sources. Captured
external documents retain their original non-user source URL and use their
explicit version/digest/window here without a GitHub fetch. Code proofs,
API-bound sources and GitHub discussion URLs retain live revalidation. Tasks
that require a [current versioned reference](versioned-documentation.md) select
it through the private integration broker. Such reads do not change the
authority or selection of manually captured evidence.

Normal implementation/coding/reviewer preparation reads selected records through
those bounded immutable revision pages in fresh sessions. The authenticated
`repository_decisions.knowledge` handoff carries typed evidence separately from
`commitments`. Semantic workers receive that selected evidence and cannot expand
it through ambient catalog tools. Selection is captured before claim and before
acceptance. Compact consumed-record references pin revisions, source hashes and
provenance, applicable area boundaries and evaluated scope, including empty
selections. Relevant changes invalidate affected work and its dependents; unrelated
records and foreign PR overlays preserve reuse. Expired, changed or missing proofs
block affected consumption. Oversized selections require narrower task scope;
paged index/history reads remain available.

Unknown types, unsupported fields and damaged selected histories fail closed.
Raw knowledge histories remain in immutable snapshots so a new type is never
silently dropped, upgraded to a decision or replaced with an empty catalog.
Unknown unrelated payloads do not prevent consumption in a demonstrably disjoint
scope. A damaged routing boundary that cannot prove isolation blocks consumption.
Existing decisions, coverage, catalogs, immutable task originals and consumed
allowances are neither migrated nor reset.

The existing catalog retains typed record history.
Original documents, test-run details and other large observations remain in the
existing content-addressed proof store. This avoids repeated semantic analysis of
the same sourced observation across sessions; expected avoided analysis exceeds
maintaining small typed records and hashes. Freshness ends at record expiry or a
consumed record/proof/scope change. No conversations or effective-settings
snapshots are copied, and no measured provider-dollar saving is claimed. Offline
fixtures cover SDK delivery for both providers, selective managed continuation,
proof freshness, paging, isolation, strict corruption handling and legacy state.
See [flake evidence](ci-flakes.md), [versioned documentation](versioned-documentation.md)
and [integration preflight](integration-preflight.md) for their live refresh
boundaries.
