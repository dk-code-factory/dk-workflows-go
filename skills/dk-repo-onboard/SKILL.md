---
name: dk-repo-onboard
description: "Start Go to handle: Onboard a repository by discovering instruction sources and reporting all discovered rules, settings and gaps in a structured inventory. Use for requested repository onboarding or an explicit discovery refresh."
---

Call the Go MCP server `dk_workflows_go` tool `start_workflow` with `skill: "dk-workflows:dk-repo-onboard"`.
Forward the user's original request verbatim, the absolute current checkout directory, and any explicit PR URL, options, agent settings and structured inputs. Go preserves the existing `dk-workflows` configuration and state namespace.

For a queued or running result, use `wait_workflow` with the same run ID (up to 20 seconds per wait) until terminal. This retrieves a result; it does not select or advance workflow stages. Use `cancel_workflow` if the user cancels. After an uncertain start response, inspect `list_workflows` rather than submitting again.

Relay the Go result or blocker. Go owns routing, configuration, state, budgets, task order, native workers, validation and publication gates. Do not perform these operations in the host agent, invoke workflow scripts, or replace a missing Go controller with host-managed work. If the MCP server is unavailable, report the installation problem; do not substitute another workflow plugin.
