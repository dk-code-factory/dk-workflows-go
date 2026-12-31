# Local workflow service

Use a dedicated Linux account with its own XDG state, Git checkouts and
prepared native SDK runtime. Start with an [observe policy](service-policy.md).
Keep the policy in an operator-controlled directory outside all repositories.
The daemon accepts local clients running as its own user. Possession of that
account permits submissions and queue administration.

```sh
export DK_WORKFLOWS_SOCKET="$XDG_RUNTIME_DIR/dk-workflows/service.sock"
dk-workflows serve --policy /etc/dk-workflows/policy.json --provider codex --max-workflows 4
```

The foreground process accepts `--runtime`, `--model`, `--provider claude` and
`--socket`. Set an explicit model or configure each workflow. The socket
directory must be owned by the service user and have mode 0700. The server
creates a mode 0600 socket. One dispatcher owns the [queue](scheduler.md).

From another terminal with the same socket setting, run

```sh
dk-workflows service health --wait 20s
dk-workflows service onboard --repository github.com/o/r --directory /var/lib/dk-workflows/repos/r
dk-workflows service submit --input /path/to/submission.json
dk-workflows service queue --after 0
dk-workflows service status --id "$JOB_ID"
```

A submission wraps the existing plugin workflow input. Use a stable key to
recover from a lost response. Record the returned job ID. The job's
`workflow` field identifies the original plugin record once admitted.

```json
{
  "repository": "github.com/o/r",
  "key": "review-example-1",
  "priority": 2,
  "depends": [],
  "workflow": {
    "directory": "/var/lib/dk-workflows/repos/r",
    "skill": "dk-workflows:dk-code-simplify",
    "request": "Inspect the parser and report simplifications without editing."
  }
}
```

Onboarding checks the Git root, origin, policy and private storage boundaries.
The service repeats these checks at dispatch. The repository must be listed
in the operator policy. Local registration alone does not authorize GitHub
operations. Remote development and PR assignments require [GitHub App onboarding](github-app.md). Use managed workspaces for development.

Run `dk-workflows service mcp` as a stdio client for the same socket.
It advertises `service_discover`, `service_submit`, `service_onboard`, `service_queue`,
`service_status`, `service_health`, `service_pause`, `service_resume` and
`service_drain`. The submission object above is also the MCP tool argument.
Disconnecting a client leaves accepted work in the queue.

## Shutdown and restart

* `service pause` stops new claims. Submissions remain available.
* `service drain` also refuses new jobs. Poll `service status` until
  `status.drained` is true. Queued jobs remain intact.
* `service resume` enables new claims and submissions. Queue mode survives
  restart. This command does not retry a failed workflow.
* SIGTERM and SIGINT close the socket and cancel active work cooperatively.
  Drain before planned maintenance. Interrupted work requires reconciliation
  before replay. Do not remove the database or publication evidence.

The [systemd unit](../deploy/dk-workflows.service) expects the binary at
`/usr/local/bin/dk-workflows`, a `dk-workflows` user and group, and the policy
at `/etc/dk-workflows/policy.json`. Keep checkouts and runtime files under
`/var/lib/dk-workflows`. The unit uses `/run/dk-workflows/service.sock`.
Set that path for clients. Startup checks the policy and SQLite connection.
The health response concerns the local service only. Verify App permissions,
model availability and isolated validation separately before production.
