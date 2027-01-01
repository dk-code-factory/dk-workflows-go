# Configured independent reviewers

Use `dk-pr-reviewers-run` to select native and registered external reviewers in
the same plan. Reviewers use the `reviewer` role and the existing sequential or
parallel scheduling and `max_parallel` setting. Choose `each_cycle` (the default),
`start`, `end`, or `both` for each reviewer. A missing required reviewer blocks
its stage. An optional omission provides no coverage. Start and end results
remain historical even when their original head is still current. An accepted
ordinary reviewer can establish current-head coverage. Managed readiness can
omit an unavailable optional reviewer when another reviewer establishes that
coverage and there are no unresolved findings, blockers or concerns. A retained
plan keeps its required assignments for all phases, even if a settings edit
removes or makes one optional before its first claim. Restore the original
selection to complete that plan. Unchanged independent reviewers keep their
original slots. Findings from either
provider follow the same independent verification gate.

Native reviewers use the selected SDK provider, model and bundled skill.
Selection checks the native provider restrictions and skill before preparing
source context or opening the assignment. Completion requires the original SDK result.
Managed PR results expose the originating identity, handle and consumed head
in `review_evidence`.

## Select a registered external reviewer

An external reviewer uses a managed PR, a clean tracked checkout at the
published head, and a privately registered HTTPS connection. Place the
connection in the [private integration registry](integration-preflight.md).
The workflow selects only the named connection and exact PR scope.

```json
{
  "skill": "dk-workflows:dk-pr-reviewers-run",
  "options": {
    "execution": "parallel",
    "max_parallel": 2,
    "reviewers": [
      {"skill": "dk-workflows:dk-code-simplify", "required": true},
      {
        "skill": "engineering:standards",
        "instructions": "Review the change for compatibility with the existing API.",
        "required": true,
        "options": {"profile": "compatibility"},
        "integrations": [
          {"provider": "plugin", "connection": "standards", "operation": "review", "scope": "example/project#42"}
        ]
      }
    ]
  }
}
```

The private registry entry pins the service, skill, version, model, optional
reasoning effort, role, options and declared independent passes. The selected
options must match the registered options. A selected model or reasoning effort
must also match the registration. The checkout and workflow inputs cannot set
the endpoint, credentials, executable or a different transport operation.

```json
{
  "version": 1,
  "connections": {
    "standards": {
      "provider": "plugin",
      "url": "https://reviews.example.net/v1/reviews",
      "token_env": "STANDARDS_REVIEW_TOKEN",
      "server": "standards",
      "plugin": "engineering:standards",
      "reviews": [{
        "host": "github.com",
        "scope": "example/project#42",
        "version": "v1",
        "model": "compatibility-review",
        "roles": ["reviewer"],
        "options": {"profile": "compatibility"},
        "passes": []
      }]
    }
  }
}
```

## HTTPS reviewer contract

Use a service that implements `dk-review-v1`. The service is responsible for
authenticating the bearer, enforcing assigned repository access, fetching the
exact pinned revisions and limiting the reviewer to its read-only assignment.
Select a service you trust with the repository and explicit review instructions.
The Go broker checks the following responses against the private registration and
retains the observed terminal evidence. The response establishes what the
registered service attested to.

All requests send `scope`, `repository_host` and `skill` as query parameters.
JSON responses echo them with `protocol`, `server`, `version`, `model` and
`reasoning_effort` when configured. Each request has a 15-second limit.

1. `GET` without `dispatch` checks access without launching a review. Respond
   with `review: true`, the authenticated `principal` and the declared
   `passes` array. Each declared pass has a unique `role` and `drivers` array.
   Return stable evidence while the registration and access remain current.
2. `POST` with `dispatch` starts the retained assignment. The JSON request
   includes `dispatch`, `capture`, canonical `repository` and `pr`, full
   `head`, `base` and `target` Git object IDs, `instructions`, and the exact
   approved `options`. It includes a `paths` list when the stage has an
   explicit path binding. The broker caps the body at 16 KiB. The service can
   acknowledge with an empty success response and must index the work by this
   dispatch ID.
3. `GET` with the same `dispatch` reads the original job. Return the same
   `principal`, `dispatch`, `repository`, `pr`, three revision IDs, the
   `request_sha256` of the exact POST bytes, a stable `handle`, and
   `state` (`queued`, `running`, `completed`, or `failed`). A terminal
   response includes `terminal_receipt`, the exact structured report string in
   `output`, its `output_sha256`, and the observed `passes` array. Completed
   reports include the managed completion checklist, `evidence` and
   `findings` arrays. Output is limited to 32 KiB.

The runtime records the dispatch before sending work and holds its local
reviewer slot while observing the result for up to 45 seconds. If the service is
unavailable or the result remains uncertain, resume with the original claim
ID. Recovery reads the same job and keeps the original attempt and allowance.
Only validated terminal output can establish coverage. Current review requires
unchanged source and access. Use an authorized retry to refresh a completed
review after the head changes. If the inputs move before an uncertain dispatch
has a verified result, targeted recovery requires the original captured inputs
and current access to its registration. When the original inputs are no longer
current, the retained run stays blocked at that assignment. Use the retained
dispatch and service records to account for the old job. Reviewing changed
inputs then requires a separately authorized run. The original run keeps its
allowances and can reuse successful unchanged siblings.

Offline TLS fixtures cover the protocol and runtime gates. Live service
deployment and quota behavior remain unverified.

### Native driver evidence

When the host explicitly declares command observations unavailable, each
role with required drivers must include exactly one
`NATIVE_REVIEW_DRIVERS_JSON=` line in its original terminal output. The JSON
array must match the ordered argument lists and report completed commands
with integer exit code zero. This is reported evidence. Any supplied command
trace must independently satisfy the captured contract, including unique
call IDs, role handles, outputs and receipts. A report cannot override a
failed or incomplete trace.
