# Comparing Alternator clients

Run `dk-workflows service capabilities` or invoke `service_capabilities`
over MCP. The result compares eleven topics across the seven supported
clients. Each cell retains separate source, documentation and test references
at the enrolled checkout's committed HEAD. Local edits do not enter the
matrix. Paths, line numbers and Git blob IDs make matches inspectable.
The digest binds all seven rows, including unavailable clients.

* `source_match` identifies vocabulary to investigate. Inspect the referenced
  implementation and corresponding tests before recommending work.
* `unknown` means the scan found no source match. A client can delegate a
  feature to its SDK or use another name.
* `unavailable` means the repository is not onboarded.
* `changed` means the observed revision differs from the reviewed baseline.
  Reassess the original design note before applying it to a new revision.

## Differences at the reviewed revisions

| Client | Behavior relevant to comparison |
| --- | --- |
| [Go](https://github.com/scylladb/alternator-client-golang/blob/be487f4771173888e77550c458d76b07135bdf94/README.md#L202) | HTTP timeouts apply to individual attempts. SDK retries and backoff can extend total duration. A caller context can bound the whole operation. |
| [Java](https://github.com/scylladb/alternator-client-java/blob/b0647f526b769e616be33f84445f5827ea446659/README.md#L956) | Node health distinguishes authorization errors from retryable failures. The HTTP client supports connection pool tuning. |
| [JavaScript](https://github.com/scylladb/alternator-client-javascript/blob/f7416b59585a85ecad77f47a323f7ca78ac8f470/README.md#L156) | Node supports background discovery and connection tuning. Edge runtimes can trigger discovery from requests and depend on stream support for gzip. |
| [Python](https://github.com/scylladb/alternator-client-python/blob/c56b4e79039825c91f5bb6faa8c399d7c558e5c1/README.md#L216) | The standard retry policy defaults to three attempts. Discovery, connect and read have separate timeout settings. Authentication is opt-in. |
| [Rust](https://github.com/scylladb/alternator-client-rust/blob/26365b8dd977085ea20b2427217a24c9cc9520ea/README.md#L66) | The crate pins SDK behavior and exposes the DynamoDB operation builder interface for supported features. |
| [C++](https://github.com/scylladb/alternator-client-cpp/blob/e0c71662d8f1da239d1a5e2b7b37e881131ff64e/README.md#L5) | The core handles live nodes, routing fallback and quarantine sampling. The AWS SDK adapter is optional. |
| [C#](https://github.com/scylladb/alternator-client-csharp/blob/f01a790db8782da62c6f234c3e5254eb18bae03d/README.md#L150) | Node health tracking is enabled by default. Server request timeouts and unhealthy nodes have distinct handling. |

For a reproducible offline scan, put the pinned Git checkouts under one
directory named by the language suffixes, then run
`DK_CLIENT_FIXTURES=/path/to/clients go test -v ./internal/clients`.
The scan reads committed files only. Run the [validation adapters](client-validation.md)
for execution evidence.

## Proactive coverage investigation

Use `service improvements --repository github.com/scylladb/alternator-client-golang`
or MCP `service_improvements` for a read-only comparison. This needs the
App and `intake.propose_improvements`. A candidate needs both documentation
and source evidence, no matching local test reference and a peer with test
evidence. A match with a recorded intentional difference stays advisory.

For automatic filing, set `"improvements": {"compression": "issue"}` inside
an exact repository policy and grant both `manage_backlog` and
`create_issues`. The default is no automatic filing. Full polls search
open issues, PRs and branches and look for previously filed coverage topics,
including closed ones. The search is lexical and can miss differently
worded work. The controller repeats the search before dispatch and uses
the issue journal for recovery. A configured template requires manual
assessment. Issue-only mode cannot be combined with intake of all issues.

The `implement` mode also requires `intake.initiate_improvements`, issue
intake, editing and validation. The issue receives the configured intake
label in labeled mode. Subsequent polling uses the ordinary issue workflow,
including investigation, original evidence, independent review and publication
checks. A missing search match alone cannot grant implementation authority.
