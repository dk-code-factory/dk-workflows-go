# Plugin verification

The Codex and Claude packages use a Go MCP stdio server and generated thin
entry skills. They preserve the existing `dk-workflows` configuration and task
namespace. The executable, host manifests and generated skills come from the
same release. The catalog and [feature inventory](../FEATURES.md) describe
supported entry points and outstanding controllers.

## Current automated checks

Offline tests exercise FIFO jobs, immutable accepted inputs, wait and workflow
cancellation, close/drain, cross-server ownership, interrupted records and
damaged state. Protocol fixtures cover initialization, tool schemas, interleaved
requests, cancellation, malformed frames, bounded waits and safe argument
errors. The generated-assets test compares the checked-in manifest and skill
bytes with the Go bundle, including `dk-develop`.

Release verification builds archives for Linux and macOS on amd64 and arm64.
It checks checksums, binary target metadata and the presence of the development
skill, guides and examples in every archive. From the extracted host archive,
it opens the server defined by each host manifest and checks that it advertises
`start_workflow`, `resume_workflow`, `answer_workflow` and the related setup
and status tools. It also admits the packaged development example in isolated
Git and XDG state under both example settings. A new CLI process reads and
resumes the same blocked workflow ID with the original validation profile.
The absent native model is the expected blocker in that smoke test. It checks
installed transport, admission and retention without provider access or
GitHub calls.

The [two-mode development acceptance fixture](development-readiness.md#offline-acceptance)
exercises the full request-to-ready workflow against local Git and simulated
services. Separately authorized live checks verified GitHub Actions waiting,
current and withdrawn flake evidence, and scoped documentation and connector
reads in the Go broker. The verification inventory records the native-provider
and managed publication-recovery limits. Native model leaves require Linux.
The macOS package can run deterministic controllers.
[Live verification inventory](https://github.com/dk-code-factory/dk-workflows-go/blob/main/scripts/live-fixture/README.md#verification-inventory)

## Historical host package check

On 2026-12-11, Codex CLI 0.165.0 added the local marketplace and installed
`dk-workflows-go@dk-workflows-go` version 0.2.0 into an isolated temporary
`CODEX_HOME`. Claude Code 2.1.341 ran `plugin validate` on that same package
and discovered its server and 29 skills. Its optional warnings concerned the
marketplace description/icon and an undeclared network host list. Those checks
made no model calls. Host CLI versions are independent of the SDK's pinned
leaf runtime versions.
