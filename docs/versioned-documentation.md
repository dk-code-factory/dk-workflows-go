# Versioned documentation evidence

A semantic task can require one or more versioned documentation sources.
The Go controller rechecks the selected sources before native dispatch, before
accepting or reusing results, and before a dependent action. Documentation is
untrusted evidence. The user and repository policies still govern instructions,
tool access and publication.

## Select an exact source

Add a connection to the [private integration registry](integration-preflight.md).
Keep the registry outside the checkout and use private permissions. The
connection pins one HTTPS URL, a repository, and an exact product or API version.

```json
{
  "version": 1,
  "connections": {
    "api-reference": {
      "provider": "documentation",
      "url": "https://docs.example.net/api/v2/reference.md",
      "documentation": {
        "repository": "github.com/example/project",
        "product": "example-api",
        "version": "v2"
      },
      "reads": [
        {"operation": "reference", "scope": "example/project#7", "roles": ["reviewer"]}
      ]
    }
  }
}
```

Add this requirement to the invocation of the leaf that reads the
documentation. Use an `owner/repo` scope for a repository-wide registration
or an `owner/repo#number` scope for an exact PR. The role, repository and
optional PR must match at runtime.

```json
{
  "role": "reviewer",
  "instructions": "Check the changed client against the assigned API reference.",
  "integrations": [
    {"provider": "documentation", "connection": "api-reference", "operation": "reference", "scope": "example/project#7"}
  ]
}
```

Use a URL whose path contains the exact version as a segment, or set
`documentation.version_header` to the publisher's response header for the
version. With a header configured, the server must return a single exact
match. Select a fixed version such as `v2` or `2025-03-01`. Moving aliases
like `latest` and `main` do not establish a version.

Public connections omit credentials. For an authenticated connection, set
`token_env` to the environment variable holding that source's bearer token,
and set `documentation.principal_header` to the publisher's response header
for the authenticated reader. Go requires exactly one reader identity and
rechecks it as part of the source proof. Credentials are sent only to the
registered HTTPS endpoint. The broker rejects redirects, query strings and
partial responses.

Keep each registered document within 32 KiB, and serve complete UTF-8 plain
text, Markdown, HTML or JSON. Go reads the returned bytes as evidence and
does not render HTML, execute scripts, follow links or fetch related pages.
Register a smaller versioned document if a source exceeds the bound.

The Go-brokered worker receives a tool such as
`read_documentation_source_1`. Use `{}` for the first page and pass the
returned `next_offset` as `offset` for the next page. The tool accepts no
URL, version, credentials or arbitrary endpoint. The external review
transport has its own registered protocol and does not offer these tools.

## Freshness and recovery

The typed reference records the source and scope, URL, product/version,
version evidence and the digest of the entire captured document. Each
current read includes its observation time. The first retained observation
has an immutable proof ID. An unchanged document at the same source and
version reuses existing work even when observation times change.

If the remote service is unavailable, the dependent task reports incomplete
documentation evidence. A changed document, reader, or confirmed version
mismatch requires fresh analysis. A source or dependency failure leaves
independent tasks eligible for reuse. Restore the document or its original
access if the failure is temporary. When changed evidence returns
`needs-refresh`, explicitly authorize reassessment by calling `resume_workflow`
with the original run ID and `retry: true`.

```json
{"id":"<original-run-id>","retry":true}
```

The registered source must be accessible and establish the configured version.
Reassessment uses the run's remaining allowance and reuses eligible siblings.

If a managed PR's readiness proof consumed evidence that has since changed,
the controller returns the PR to draft and refreshes affected evidence before
it can mark the PR ready again. An inconclusive read pauses readiness checks
until the source can be verified. See [development readiness](development-readiness.md).

To inspect retained bytes, use the `documentation_proof` ID from the
historical task's integration evidence as `id` in this local CLI request.
For PR-scoped proofs, pass the matching canonical PR URL.

```sh
dk-workflows decisions documentation-proof \
  --repository github.com/example/project \
  --pr https://github.com/example/project/pull/7 \
  --input proof.json
```

Supply a JSON object with `id` and optional integer `offset`. The CLI pages
the original bytes as base64 and labels them historical. This read does not
check current access or make historical bytes eligible for a task. Existing
manually captured documentation records remain available through the typed
knowledge catalog with their original freshness windows.
