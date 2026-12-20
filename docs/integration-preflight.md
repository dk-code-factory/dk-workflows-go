# Integration requirements

A task can declare `integrations` at the same level as its invocation's `skill` or `instructions`. A direct MCP `start_workflow` request can declare the same field. Each entry names one provider, connection, operation and exact scope. A required task blocks before native execution when any of its selected reads lacks current access. Independent tasks continue according to the existing task dependency graph.

```json
{
  "instructions": "Review the change against the assigned issue.",
  "role": "reviewer",
  "integrations": [
    {"provider": "github", "connection": "repository", "operation": "issue", "scope": "example/project#42"},
    {"provider": "jira", "connection": "team", "operation": "issue", "scope": "APP-42"}
  ]
}
```

The native GitHub connection uses the active `gh` account and the selected repository. Its read operations are `repository` with an `owner/repo` scope, and `issue` or `pull-request` with an `owner/repo#number` scope. GitHub metadata distinguishes authenticated identity from the requested resource. Marking a read as required grants no GitHub write action.

## Private connection registry

For Jira Cloud and remote MCP-backed sources, set `DK_WORKFLOWS_INTEGRATIONS_FILE` to an absolute path outside the checkout. The registry is a regular private file such as one with mode `0600`. Configure credentials through the named environment variables and keep their values out of the file, task inputs, and source responses. For Jira, omit `user_env` for bearer authentication, or set it to the user environment variable for Jira Basic authentication.

```json
{
  "version": 1,
  "connections": {
    "team": {
      "provider": "jira",
      "url": "https://example.atlassian.net",
      "token_env": "TEAM_JIRA_TOKEN",
      "user_env": "TEAM_JIRA_ACCOUNT",
      "reads": [{"operation": "issue", "scope": "APP-42", "roles": ["reviewer", "implementation"]}]
    },
    "internal": {
      "provider": "mcp",
      "url": "https://mcp.example.net/stream",
      "token_env": "INTERNAL_MCP_TOKEN",
      "server": "internal-sources",
      "reads": [{
        "operation": "issue",
        "scope": "APP-42",
        "roles": ["reviewer"],
        "tool": "read_assigned_issue",
        "arguments": {"issue": "APP-42"}
      }]
    }
  }
}
```

For a provider of `plugin`, include the registered `plugin` identity in `PLUGIN:SKILL` form. Plugin reads use the same authenticated HTTPS MCP transport. The packaged runtime discovers the selected server's tool and checks its read-only annotation. Register only a tool whose service enforces the configured read operation. Tool annotations come from the server, so the private registration controls what the runtime may invoke.

An MCP source tool returns a successful structured result containing `scope`, `principal`, `revision` and `text`. The scope echoes the exact registration. The principal and revision identify the authenticated read and source generation across sessions. An access denial can appear as HTTP 401/403 or a structured error disposition of `permission-denied`. Tool discovery without an authenticated result establishes presence only. The model receives a source-specific tool with no arguments and cannot choose a new host, request or tool. The broker caps remote responses and delivers a bounded text projection.

For a versioned HTTPS document, use the [documentation source registration](versioned-documentation.md).
The broker keeps document text separate from instructions and revalidates its
application version and complete content before using the task result.

For independently executed reviewer assignments, see [configured independent reviewers](independent-reviewers.md). A reviewer uses a separate privately registered operation and terminal evidence contract.

## Recovery

| Outcome | Meaning |
| --- | --- |
| **missing** | The named connection or discovered read tool is absent. |
| **permission-denied** | The scope or role lacks an allowlisted read, or the authenticated service denies access. |
| **needs-refresh** | A current read confirms a changed source revision, access identity, documentation version or content digest. |
| **temporarily-unavailable** | The transport, API or current source identity cannot be established. A remote 404 may conceal permission and is treated as unavailable. |

Inspect the private workflow status, restore access or its original connection, and resume using the same run ID. The runtime retains the selected task requirements even when it blocked before a native claim. The original result and consumed allowances remain available. Changed access, schema, resource identity or content prevents stale reuse or a dependent publication, and a new active assignment uses the ordinary refresh and retry controls. Completed unrelated tasks remain eligible for reuse.

The broker's access observations are evidence. Repository decision and publication checks still govern local writes and mutations. Offline fixtures cover the status matrix, scoped reads, token protection, independent tasks and revocation.
