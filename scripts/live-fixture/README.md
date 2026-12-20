# Live acceptance fixtures

Run these exercises only with explicit permission to use the named fixture
repository, provider quota, and source services. Each command authorizes one
provider and scenario on one repository. Provisioning the repository, editing
the flake declaration, and revoking connector access are separate operator actions.
Ordinary Go tests, CI, and release builds do not invoke this driver or compile
its observer and interruption handler.

## Prepare the isolated inputs

- Copy [the fixture repository](testdata/repository), including its hidden
  workflow directory, into a dedicated GitHub repository. Keep the project
  repository and production service data out of the fixture. Commit these
  files on a dedicated base and retain its full SHA. Enable GitHub Actions.
  The fixture job checks out the exact PR head.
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
| `restricted` | Run once for Codex and once for Claude. Each native result must use its provider's restricted SDK configuration, deny native approvals, read the approved sentinel, refuse a read outside the checkout, and run the exact selected test with a joined Go process and retained execution receipt. |
| `ci` | Run for each provider. The original development request may publish one draft with an owned fixture branch. The driver interrupts its private MCP process after the original native creation response is durable. It resumes the same workflow ID and checks the original operation, response digest, pre-PR receipts, exact failing and repaired Actions heads and attempts, a targeted test receipt, and one ready PR. The original fixture regression must independently verify both the requested answer and label. The driver compares the original test and CI blobs and verifies the flake marker is absent at both heads. |
| `flakes` | Pass `--flake-phase inspect` and read the proposed declaration data from `result.json`. After an authorized maintainer adds the exact declaration, pass `--flake-phase current`. Verify its current classification while raw CI remains failed. After the maintainer withdraws it, pass `--flake-phase withdrawn` against the same failed head and attempt. |
| `sources` | First run captures the documentation proof, authenticated connector read, and an independent reviewer. A separate retained request checks the genuinely missing connection. Change only the document content and pass `--sources-changed`. This authorizes a read-only continuation to observe invalidation, followed by one explicit retry on the same ID to refresh the document review. After that evidence is saved, revoke the scoped connector credential at its service and pass `--sources-revoked`. The final continuation must block only that connector task and reuse the other results. |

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
original run. Continue a failed or blocked development run only after
reviewing that run's retained state and supplying `--continue-workflow`.

Keep the fixture state private. The controller's own receipts and transcripts
live alongside `result.json` and can include dedicated fixture data. Share
only reviewed evidence from fulfilled cells. No live provider, fixture GitHub,
or source outcomes are included in the repository. The initial inventory
records the current verification state.

| Coverage | State |
| --- | --- |
| Explicit operator authorization, environment isolation, no replay after unconfirmed start, retained receipt and attempt checks | Offline driver tests |
| Fixture Go source, regression test, tagged controller build and default build | Offline |
| Codex and Claude live restrictions, selected test, publication recovery and real CI | Pending fixture and quota authorization |
| Current and withdrawn flake evidence, current and refreshed documentation, missing and revoked connector | Pending dedicated GitHub and source fixture authorization |

Run the driver checks without network access.

```sh
python3 -B scripts/live-fixture/test_run.py
```
