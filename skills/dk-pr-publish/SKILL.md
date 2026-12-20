---
name: dk-pr-publish
description: "Start Go to handle: Publish prepared PR changes, replies, reviews and authorized merges with current checks and recovery records."
---

Call the Go MCP server `dk_workflows_go` tool `start_workflow` with `skill: "dk-workflows:dk-pr-publish"`.
Forward the user's original request verbatim, the absolute current checkout directory, and any explicit PR URL, options, agent settings, an explicit reuse contract, explicit structured validation profile/test selections and structured inputs. Go preserves the existing `dk-workflows` configuration and state namespace.

Forward one explicit action in inputs.publication. Use the canonical PR URL, full reviewed head and base SHA, and current target branch tip. Forward the exact authorized payload. Merge requires its own explicit user authorization. Review posting accepts the post-review action. See ../../docs/pr-publication.md for action fields and recovery.

For a queued or running result, use `wait_workflow` with the same run ID (up to 20 seconds per wait) until terminal. This retrieves a result; it does not select or advance workflow stages. Use `cancel_workflow` if the user cancels. After an uncertain start response, inspect `list_workflows` rather than submitting again.

For an explicit continuation, inspect the retained run with `workflow_status` or `list_workflows` and call `resume_workflow` with its existing ID. Forward an explicit retry or recovery claim only when supplied by the user. Resume preserves the accepted request and permissions; never submit another start to resume work.

Relay the Go result or blocker. Go owns routing, configuration, state, budgets, task order, native workers, validation and publication gates. Do not perform these operations in the host agent, invoke workflow scripts, or replace a missing Go controller with host-managed work. If the MCP server is unavailable, report the installation problem; do not substitute another workflow plugin.
