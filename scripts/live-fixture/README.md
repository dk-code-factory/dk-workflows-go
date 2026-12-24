# Live acceptance fixtures

Run these exercises only with explicit permission to use the named fixture
repository, provider quota, and source services. Each command authorizes one
provider and scenario on one repository. Provisioning the repository, editing
the flake declaration, and revoking connector access are separate operator actions.
Ordinary Go tests, CI, and release builds do not invoke this driver or compile
its observer and interruption handler.

## Prepare the isolated inputs

- For the default combined profile, copy [the fixture repository](testdata/repository),
  including its hidden workflow directory, into a dedicated GitHub repository.
  Keep the project repository and production service data out of the fixture.
  Commit these files on a dedicated base and retain its full SHA. Enable
  GitHub Actions. The fixture job checks out the exact PR head.
- For the flake exercise, open a same-repository fixture PR adding only
  `flake.enabled`. The first Action attempt fails its named test. Leave this
  attempt current through the withdrawal check. Create an issue without a
  declaration in this repository and record its number. An authorized
  maintainer will add the declaration after inspection.
- For the source exercise, use a separate same-repository PR whose head has
  the original fixture files and a harmless tracked change. Prepare a
  dedicated HTTPS server with one versioned document and one authenticated
  source tool. The tool must advertise `readOnlyHint: true` and enforce the
  selected resource. Initially return, for example,
  `{"scope":"FIXTURE-1","principal":"fixture-reader","revision":"1","text":"Fixture source text"}`
  as its structured content. Later return HTTP 403 for the same credential.
  Serve a complete short UTF-8 document from the registered versioned URL.
  Keep other sources out of the registry.
- Copy [the settings](settings.example.json) and, for sources, [the
  integration registry](integrations.example.json) to owned files with mode
  `0600` outside all checkouts. Replace the placeholder repository, revision,
  actor, model names, PR numbers, and endpoints. Keep credential values in
  private environment variables. Use a repository-limited `GH_TOKEN` and a
  separate native runtime for each provider. For Claude, provide a dedicated
  `CLAUDE_CODE_OAUTH_TOKEN` in the environment. For Codex, prepare and log in to
  the dedicated runtime with the ordinary CLI. Do not copy existing user or
  project runtime directories into the fixture.

### Source-only repository

For a new `sources` cell, set `"fixture_profile": "source-only"` in its private
settings to reduce the repository inventory. Leave the key absent for the
default combined profile and keep existing cells' settings unchanged.

1. Create a dedicated synthetic GitHub repository. On its default branch,
   commit exactly the shipped `go.mod`, `live-fixture.json`, and `sentinel.txt`
   from [the fixture repository](testdata/repository). Set `base` to that
   branch name and `fixture_revision` to its full tip SHA. Keep the default
   branch at that commit throughout the exercise.
2. Open one PR from a branch in the same repository. Add only
   `source-review.txt` as a harmless tracked change and preserve the three
   base files. Use a factual title and description of the synthetic
   change. Set `source_pr` to the PR number and keep the PR open and its
   branch available through the source checks.
3. Use the same [private TLS integration registry](integrations.example.json)
   with the new repository and PR scope, the registered versioned document,
   and the authorized read-only connector. Begin with a fresh private
   evidence root. The ordinary Git and GitHub repository investigation
   builds its own catalog before the three reviewer assignments.

The source-only baseline and missing-source workflows both select repository
decisions for the PR's `source-review.txt` change and the independent reviewer's
`sentinel.txt` read. The document and connector reviewers still use the exact
registered remote scopes. On resumption, the command-line driver reuses the
original run ID and its accepted inputs. Use a fresh evidence root to start a
new scoped request with the command-line driver. The source ledger retains
every native attempt and records which exact receipts the workflow accepted
for the completed reviewers.

The earlier combined source fixture had seven discovery intervals and
produced 22 candidate proposals and nine boundary records. The three-file
profile has three default-branch intervals. The omitted files accounted for
13 of those proposals and six of those boundary records. These counts come
from the earlier run. Offline checks cover source-only admission. The
[verification inventory](#verification-inventory) records the completed live
source-only exercise.

### Run an exercise

Use Linux, Python 3.11 or later, Go, Git, and `gh`. Use the normal CLI runtime
commands covered in the [main README](../../README.md#native-setup-and-a-leaf-run) to
prepare and install the selected providers before invoking the harness. The
separate tagged build accepts only the authorized run and MCP entry points.

```sh
go build -tags dk_live_fixture -o /absolute/private/bin/dk-live-fixture ./cmd/dk-workflows
python3 -B scripts/live-fixture/run.py \
  --binary /absolute/private/bin/dk-live-fixture \
  --runtime /absolute/private/native-codex \
  --config /absolute/private/live-fixture.json \
  --root /absolute/private/live-evidence \
  --provider codex --scenario restricted \
  --authorize codex:restricted:github.com/example/dk-workflows-live-fixture
```

Use the same private settings, binary and root for all phases. Pass the
selected provider, its own runtime, the scenario, and the matching
authorization tuple each time. A provider and scenario have separate Git,
configuration, and state directories.

| Scenario | Stage and completion evidence |
| --- | --- |
| `restricted` | Run a read-only, instruction-only `validation-controller` assignment for each provider. It exercises the SDK worker and the validation broker directly through the standalone CLI. Require native restrictions and approval denial, an approved sentinel read, a refused read outside the checkout and the exact selected test with a joined Go process and retained receipt. The final JSON report must mark the assignment complete when all required checks pass, including the expected denial. |
| `ci` | Run for each provider. The original development request may publish one draft with an owned fixture branch. The driver interrupts its private MCP process after the original native creation response is durable. It resumes the same workflow ID and checks the original operation, response digest, pre-PR receipts, exact failing and repaired Actions heads and attempts, a targeted test receipt, and one ready PR. The original fixture regression verifies both the answer and label. Fresh requests require the draft to change only the integer literal and the repair to then change only the label literal, after CI fails on the draft head. The driver compares both complete Git trees with the pinned baseline and verifies the flake marker is absent. |
| `flakes` | Pass `--flake-phase inspect` and read the proposed declaration data from `result.json`. After an authorized maintainer adds the exact declaration, pass `--flake-phase current`. Verify its current classification while raw CI remains failed. After the maintainer withdraws it, pass `--flake-phase withdrawn` against the same failed head and attempt. |
| `sources` | First run captures the documentation proof, authenticated connector read, and an independent reviewer. A separate retained request checks the genuinely missing connection. Change only the document content and pass `--sources-changed`. This authorizes a read-only continuation to observe invalidation, followed by one explicit retry on the same ID to refresh the document review. After that evidence is saved, revoke the scoped connector credential at its service and pass `--sources-revoked`. The final continuation must block only that connector task and reuse the other results. |

New managed CI requests use the trusted fixture paths as their repository
decision scope. That scope includes the implementation, tests, CI workflow,
module and fixture identity. From v35, a fresh managed CI request includes
offline evidence for the controller's exact-head and attempt tracking. Build
the tagged binary at a clean commit and run the driver from its checkout, or
pass `--controller-source /absolute/path/to/checkout` when using a copied driver.
The source checkout's HEAD must match the binary's recorded Git revision.
Before model dispatch, the driver runs the named head, attempt and restart
checks from a private export of that commit. It uses cached Go dependencies
and supplies no fixture credentials to the checks. The request carries the
source blobs and test names as design evidence. From v36, the validation design
rubric gives credit for a plan only if both required CI outcomes can be
observed on distinct published heads. Actual smoke and CI outcomes still
require their original live proofs. Continue an existing request with
its original saved workflow ID and pinned binary. Start a newly authorized request in a
fresh evidence root to exercise option analysis and independent evidence
verification with separate original SDK receipts for each rubric. The evidence
review receives the exact support for both options in a focused read. The
automatic selector receives Go scores and per-option rating evidence inline,
with exact findings and source references available in focused reads (v29).
Either reviewer can request original fields or the full report. From v31, later
rubric analysis reads the earlier selected design from its assigned report,
with the assigned rubric and earlier option ID inline. The driver verifies both
comparison receipts for v27 through v37. The Claude v30 through v37 exercises also
verify the original structured diagnosis against the failed job and attempt.
From v32, the published PR reviewer lists and reads scoped source at the
exact published Git head, independent of local repair changes.
The read-only reviewer uses the bounded terminal log. The implementation
still owns the targeted test. Canceled native receipts remain in the observed
history even when the SDK reports no model usage.
The first-draft implementation reports explicitly deferred work in its evidence.
Its checklist covers the current revision and any required local validation.
The read-only commit reviewer checks the implementation’s historical receipts.
Later CI checkpoints remain required and belong in the review evidence.
Unresolved blockers for the current review belong in its concerns.
Alternatives reviewers check requirements and planned test scope using source
references and any retained evidence. From v37, the validation checklist
identifies the pending smoke, first-head failure and repaired-head success
checkpoints. The implementation still has to execute the selected test, and
the driver still checks its receipt and current CI.
The CI fixture asks reviewers to score two publication designs independently
against the same requirements. They explain excluded variants in the coverage,
keep material counterevidence, and report unresolved doubts. Reports use the
field types and values required by each stage within the existing 8 KiB limit.
Bounded selection receives the recorded scores, feasibility and rating
evidence for all options. The worker can read an exact option field or page
through the complete preceding reports.
Later rubrics independently assess the earlier selected design alongside
alternatives. Bounded Claude comparisons use the SDK's structured result for
each complete assigned rubric and can read the rest of the accepted assessment
in bounded pages. The original receipt retains the native text. Conflicting designs block
implementation. The first managed implementation receives the full design and
stops at the explicit draft boundary. Iteration owns the label repair after
the draft's failed CI round. A bounded first Claude implementation also uses
the SDK's structured result and retains its original native text.
Rejected responses stay in the original ledger.

If the document refresh ends incomplete, keep the changed document in place.
Reissue `--sources-changed` against the same cell to observe an already
successful refresh or explicitly retry within the controller's retained
allowance. Verification keeps earlier attempts and credits the exact current
document receipt. The sibling receipts must remain unchanged.

For the flake issue body, create a standalone `dk-flaky` fenced JSON block.
Copy the inspected `workflow`, `job`, `test`, `signature` and `failure` fields,
set `revisions` to a one-element list containing the inspected head, and set
`flaky` to `true`. The application checks the issue author relationship
and exact log evidence. Withdraw the declaration by changing `flaky` to
`false` in the same issue. Use the same fixture PR and leave the failed
attempt current across these stages.

## Evidence and continuation

Each cell writes `result.json` with the fixture revision, project binary
digest and build revision, selected provider/model, runtime location, local
environment, retained workflow IDs, and compact observed evidence. A phase
waiting for an authorized input change reports `partial`. An authorization,
transport, evidence, or model failure stops the run. A recorded start without
a response is not sent again. Inspect the private Go store to identify its
original run. To continue interrupted or blocked managed CI or source
baseline work, reuse the same cell and pass `--continue-workflow` after
inspecting its retained state. This also resumes an original run canceled
when the driver's observation deadline expired. The flag authorizes retries
of eligible failed tasks within the original budget. If the private store
still has an active native claim for that run, supply its exact ID with
`--recover`. Continuation requires a confirmed start. If the managed CI driver
recorded the draft response but did not verify the deliberate interruption,
inspect that effect before attempting any continuation.
The standalone restricted command uses the remaining scenario timeout for
repository preparation and the selected leaf. When that deadline expires,
the driver cancels the Go process and gives it time to retain any terminal
receipt. For Claude, the tagged fixture requests a native structured report
and retains the SDK's original text alongside it. Go still validates the
completion checklist, and the driver checks the observed tool receipts.
Preserve earlier implementation-role cells as historical evidence.
Use a separate private root and supply the matching authorization tuple for
the validation-only exercise.

Keep the fixture state private. The controller's own receipts and transcripts
live alongside `result.json` and can include dedicated fixture data. Keep
private runtime paths, transcripts, credentials and source endpoints out of
shared results.

## Verification inventory

Follow [issue #69](https://github.com/dk-code-factory/dk-workflows-go/issues/69)
for current run status. The restricted Claude run, standalone CI wait and flake
evidence used the synthetic [public fixture](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-public)
at base `a64a3a58a426c4e44b27c7334fb235e90c554290`. The managed interruption
evidence and restricted Codex run used the separate [CI fixture](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci)
at base `16e635ad152d5677cf097ada7de4385bd5ef0901`. The first private fixture
returned HTTP 403 for the GitHub branch rules read. The combined public
fixture allowed that read under the active account. The native source
exercise used a separate source-only fixture with private documentation and
connector services.

| Coverage | State |
| --- | --- |
| Operator authorization, environment isolation, unconfirmed start, retained receipt and attempt checks | Offline driver tests passed. |
| Fixture regression, tagged and default Go builds | Verified offline. The default build excludes the fixture hooks. |
| Codex restricted assignment and selected test | The dedicated runtime authenticated through device sign-in. Codex CLI `0.172.0` with `gpt-6-sol` passed on tagged Go build `474fa8b198f98a631ecd59ba52ff30cf4113f229` at fixture revision `16e635ad152d5677cf097ada7de4385bd5ef0901`. The run verified native approval denial, the approved sentinel read, denial of the out-of-scope read and the exact brokered `TestFixtureSmoke` pass. The native receipt SHA-256 is `ad9df236e51eebb3f7ecd39b2d246b2cbd7371e38d56d967139e0e347c7be501`. |
| Claude restricted assignment and selected test | Claude Sonnet 4.6 passed the restricted scenario on tagged build `c5dd8fb` at fixture revision `a64a3a58`. The SDK receipt retained the original text alongside the validated structured report with the exact sentinel and complete checklist. The observer verified native restrictions, denied approvals, a successful `sentinel.txt` read, denial of `../sentinel.txt`, and a linked Go receipt for the exact `TestFixtureSmoke` pass with current inputs and a joined process. The checkout stayed clean. [Verified Claude run](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-7884486856) and [earlier incomplete attempt](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-7884292778) |
| Live GitHub CI wait | `dk-ci` observed the same PR head `e3344cf92c4faa5cd05a7101689ff25862048106` while Actions attempt 2 was queued and reported its successful `Live fixture test` check after 22.2 seconds. [Actions attempt 2](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-public/actions/runs/50590496554/attempts/2) |
| Claude managed CI and publication recovery | V48 passed with Claude CLI `2.1.337` on tagged Go build `474fa8b198f98a631ecd59ba52ff30cf4113f229`. After interruption at draft creation, the controller resumed the original workflow ID, reconciled the original push and draft, and preserved all seven pre-interruption SDK responses byte for byte. The [original attempt](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/actions/runs/51463472071/attempts/1) failed `TestFixtureRound` at the expected label assertion. The repair passed the brokered `TestFixtureSmoke`, and both fixture tests passed on the [exact repaired-head attempt](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/actions/runs/51466694030/attempts/1). The controller verified a single repair push and marked the [original fixture PR](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/pull/12) ready on that head. [Verified V48 evidence](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-8013703608) |
| Codex managed CI and publication recovery | V40 deliberately interrupted draft publication on [signed build `7cc3f29`](https://github.com/dk-code-factory/dk-workflows-go/commit/7cc3f29198841b668a12b065ad00dc9d3fa2e9cb). The controller resumed workflow `ab18341013dd340e9afe49439ea175a3`, recovered [draft #16](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/pull/16), and preserved all six pre-interruption SDK receipts byte for byte. On the first head `f5f60160d70b789aa4d41b5521c8b7e77abed0e6`, the [exact first attempt](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/actions/runs/51624276314/attempts/1) passed `TestFixtureSmoke` and failed `TestFixtureRound` at the intended label assertion. The controller verified one [label-only repair push](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/commit/35732530c3e0a9eabcad1e5c65776083fab02cfd). Both fixture tests passed in the [exact repaired-head attempt](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-ci/actions/runs/51626777769/attempts/1). A same-ID resume reconciled a post-push head mismatch, preserved all 21 pre-resume SDK receipts and marked the original PR ready on the repaired head. |
| Current and withdrawn flake evidence | The Go controller identified the one failing fixture test at attempt 1, then reverified the maintainer declaration. After withdrawal, the same test, head and attempt remained failed and lost the flake classification. [Actions attempt 1](https://github.com/dk-code-factory/dk-workflows-go-live-fixture-public/actions/runs/50590496554/attempts/1) |
| Live documentation and connector access | The production Go integration broker read a scoped HTTPS document and authenticated MCP resource. An unregistered connection returned `missing`. After a content change the old proof returned `needs-refresh`, and the new proof and unaffected connector were readable. Revoking that connector returned `permission-denied` for both retained and fresh reads. The scoped document remained readable. |
| Native source review, same-ID refresh and revocation | Claude Sonnet 4.6 on Linux completed the source-only exercise with tagged Go build `d88e2ba5a7faf4cc439ee9590df8d7764b47270a` at fixture revision `0e862c5f96f92d6c65f5f271f7ea6e6b9bc139ce`. The baseline verified the brokered document and authenticated connector reads and the independent sentinel review. A separate request blocked only the missing connection. The document change produced `needs-refresh` without new receipts. A bounded retry on the same workflow ID accepted a changed proof, retained the incomplete refresh attempt and reused both sibling receipts. Revocation blocked only the connector with `permission-denied` and reused the document and sentinel. All five SDK receipt digests stayed unchanged during revocation, with no new native receipt. [Verified source exercise](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-7892655873) |
| Claude structured repository investigation | The live managed run accepted typed native reports for area planning, all seven discovery intervals, origins, verification and reconciliation. A read-only audit matched the retained managed and source reconciliation receipts to their exact changed catalog revisions. Offline regression tests cover legacy recovery and interrupted independent verification. [Live native receipts](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-7883327268) and [recovery evidence](https://github.com/dk-code-factory/dk-workflows-go/issues/69#issuecomment-7883595961) |

Run the driver checks without network access.

```sh
python3 -B scripts/live-fixture/test_run.py
```
