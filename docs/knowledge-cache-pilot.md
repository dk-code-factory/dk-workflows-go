# Selected knowledge cache pilot

Semantic leaves can opt into the SDK's typed `data` pipeline for knowledge that
the Go controller has already selected and validated. Inline delivery remains
the default. This pilot changes delivery only; the existing decision store owns
the original records and their evidence.

Add the following to the semantic request's inputs:

```json
{"knowledge_cache": true}
```

For example, a direct `run` request can include:

```json
{
  "id": "api-review",
  "invocation": {
    "role": "reviewer",
    "instructions": "Review the API consumer against the selected evidence."
  },
  "inputs": {"knowledge_cache": true}
}
```

The normal controller must provide the repository knowledge selection. Supplying
`repository_decisions` in JSON cannot create that controller provenance. The
pilot applies to roles that consume repository decisions. Other roles retain
their ordinary delivery, and an empty knowledge selection opens no cache. Input
bindings that narrow a leaf's inputs must include `knowledge_cache` to retain
the opt-in. Do not pass the option to deterministic controllers that accept only
their own registered inputs.

During execution, workers receive four read-only tools:

- `knowledge_cache_list`
- `knowledge_cache_get`, with `{"key":"ORIGINAL_KNOWLEDGE_ID"}`
- `knowledge_cache_search`
- `knowledge_cache_export`

Search matches record IDs and knowledge kinds. Use `get` or `export` to read the
complete original summary and payload; summaries are not copied into metadata.

The cache contains only the exact selected records. Its scope does not replace
the controller's richer path, branch, area, condition or PR-overlay selection.
Knowledge remains untrusted evidence; it grants no instructions, permission,
required-check waiver or current CI readiness. Existing proof readers remain
available according to the original assignment.

The native prompt replaces the knowledge `entries` array with a stable delivery
identity. It keeps the selected proof references and fingerprint. The original
request retains every record, and existing capture, acceptance and reuse checks
still consume the original projection. A cache hit never skips source validation.

The SDK dataset is keyed by repository, selection fingerprint and complete
projection bytes. Identical projections share a derived build across workflows.
A changed selected projection uses another key; existing readers remain pinned
to their original snapshot. Ingestion and guard review are deterministic Go
callbacks and perform no model work. Each execution closes its access, catalog
and file store after its native session settles, including on failure.

`SDKWorker.Prepare` describes the same prompt and tool metadata without opening
cache storage. Its cache tool handlers are inactive; `Execute` binds the live
reader for the duration of the native session.

The pilot requires Linux SDK file storage. Derived state lives under
`${XDG_STATE_HOME:-~/.local/state}/dk-workflows/v2/knowledge-cache/sdk-v1` with
private permissions. Cache errors fail the opted-in leaf rather than silently
changing delivery. The cache uses finite SDK limits; authoritative evidence stays
in its original store. Removing the opt-in restores inline delivery for a new
request; changing an accepted request remains subject to normal continuation
rules. No automatic source watch, background model ingestion or authoritative
state migration is included.

The selected projection is limited to 8 KiB of canonical JSON. SDK records and
tool responses have separate 8 KiB limits on their encoded JSON. Escaping can
expand text such as `<` into `\u003c`, so a valid canonical projection can still
exceed an SDK limit. Cache construction rejects oversized encoded records before
native work. Tool responses are checked during the session and can also fail
their bound. Limits never truncate records; unreadable required evidence must be
reported incomplete. Inline delivery remains available for a new request with
the opt-in omitted.

## Compare delivery

Use the same selected knowledge in two fresh assignments, one with the option
omitted and one enabled. Compare the prepared prompt bytes plus instructions and
tool schemas, then include actual tool results in the delivered-context total.
Small selections can cost more context because the tools have their own schemas.
Compare first-build and repeated-build time separately from native execution.

Offline regression checks:

```sh
go test ./internal/knowledgecache -count=1
go test ./internal/workflow -run '^TestKnowledgeCache' -count=1
```

These tests establish behavior with offline adapters. They do not measure native
token, dollar or latency savings. Stage scheduling, findings and decision-store
migration remain separate work.
