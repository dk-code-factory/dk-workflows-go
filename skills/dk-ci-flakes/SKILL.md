---
name: dk-ci-flakes
description: "Start Go to handle: Actively scan CI history and GitHub issues for flaky-test evidence, or inspect saved observations for a failed PR check."
---

Call the Go MCP server `dk_workflows_go` tool `start_workflow` with `skill: "dk-workflows:dk-ci-flakes"`.
Forward the user's original request verbatim, the absolute current checkout directory, and any explicit PR URL, options, agent settings, an explicit reuse contract, explicit structured validation profile/test selections and structured inputs. Go preserves the existing `dk-workflows` configuration and state namespace.

Use inputs.flakes.mode registry for the PR base repository. Set action to discover for an explicitly requested history scan, status for offline pages, list or sync to refresh linked issues, or show with one exact target. Use targets to narrow discovery and offset and limit for paging. Set compact to false for original proof details. For a current PR failure use mode inspect. For issue declarations use mode discover with explicit issues. See ../../docs/ci-flakes.md. These actions grant no rerun permission.

For a queued or running result, use `wait_workflow` with the same run ID (up to 20 seconds per wait) until terminal. This retrieves a result; it does not select or advance workflow stages. Use `cancel_workflow` if the user cancels. After an uncertain start response, inspect `list_workflows` rather than submitting again.

For an explicit continuation, inspect the retained run with `workflow_status` or `list_workflows` and call `resume_workflow` with its existing ID. Forward an explicit retry or recovery claim only when supplied by the user. Resume preserves the accepted request and permissions; never submit another start to resume work.

Relay the Go result or blocker. Go owns routing, configuration, state, budgets, task order, native workers, validation and publication gates. Do not perform these operations in the host agent, invoke workflow scripts, or replace a missing Go controller with host-managed work. If the MCP server is unavailable, report the installation problem; do not substitute another workflow plugin.
