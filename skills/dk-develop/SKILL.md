---
name: dk-develop
description: "Admit an issue or plain-language development request before a PR exists; Go preserves its identity, source criteria and original scoped authority."
---

Call the Go MCP server `dk_workflows_go` tool `start_workflow` with `skill: "dk-workflows:dk-develop"`.
Forward the user's original request verbatim, the absolute current checkout directory, and explicit options, agent settings, an explicit reuse contract, explicit structured validation profile/test selections, structured inputs, scoped integrations, decision_policies and development options. Forward an issue URL or caller admission_key when supplied. Forward link_pr, initial_publication and manage_readiness only with the user's explicit authorization for those actions. See ../../docs/development-workflow.md. Go preserves the existing `dk-workflows` configuration and state namespace.

Keep the caller admission_key for this intent; a deliberately new request uses a new key. Leave pr empty at admission. Associate an eventual actual PR with link_development_pr and the existing ID only when the original request explicitly authorized local link_pr; an originless admission also needs an explicit canonical repository binding. Follow list_workflows next_before with before until the original request is found.

For a retained decision, use answer_workflow with the original user statement and the exact reported question and governing fingerprint. Record an action permit only when explicitly granted. Resume separately.

For a queued or running result, use `wait_workflow` with the same run ID (up to 20 seconds per wait) until terminal. This retrieves a result; it does not select or advance workflow stages. Use `cancel_workflow` if the user cancels. After an uncertain start response, inspect `list_workflows` rather than submitting again.

For an explicit continuation, inspect the retained run with `workflow_status` or `list_workflows` and call `resume_workflow` with its existing ID. Forward an explicit retry or recovery claim only when supplied by the user. Resume preserves the accepted request and permissions; never submit another start to resume work.

Relay the Go result or blocker. Go owns routing, configuration, state, budgets, task order, native workers, validation and publication gates. Do not perform these operations in the host agent, invoke workflow scripts, or replace a missing Go controller with host-managed work. If the MCP server is unavailable, report the installation problem; do not substitute another workflow plugin.
