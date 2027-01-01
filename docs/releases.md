# Release control

Use the private service socket with a verified, onboarded App installation.
The operator submits JSON with `dk-workflows service release --input request.json`
or the same fields to `service_release`. Keep this tool restricted to trusted
operators. Approval digests bind content. Authentication depends on socket
access and GitHub environment protections.

For Go, Java, JavaScript, Python and Rust start with a read-only request like

```json
{
  "action":"plan",
  "repository":"github.com/scylladb/alternator-client-python",
  "notes":"Refresh discovery after a timeout",
  "changelog":"Fixed stale nodes during failover",
  "compatibility":"No exported API or wire changes"
}
```

Review these statements manually. They stay in the journal. Each workflow
controls its own published notes. Supply an explicit stable vMAJOR.MINOR.PATCH
for the first release or to override the proposed next patch. Existing tags
and releases set a lower bound. Any change in the pinned workflow blobs
requires adapter review.

1. With preparation and the additional `release_preview` permission, repeat
   the request with action `preview`, explicit version, `source` identifying
   the decision and `approval` equal to the reviewed `preview_approval`.
   This dispatches real Actions work on main.
2. Check `status` with repository and version. Repeat the plan after success.
   Publication requires a matching preview, unexpired artifact metadata with
   a SHA-256 digest and a protected release environment. Metadata alone
   cannot prove package contents.
3. Only when authorized, use action `publish` with `publication_approval` as
   the new approval and the decision source. Both explicit and automatic
   publication modes require this input. No background release is scheduled.
   The App needs Actions write and environment read access. GitHub still
   controls environment approvals.

Dispatch records are unique by repository, phase and version. On failure
preserve the journal and check status. A missing run ID or changed head
requires investigation. Never infer a successful publication from dispatch,
retry an ambiguous send or replace a published version. GitHub resolves main
at dispatch time. A concurrent branch change can be detected on observation
but cannot be prevented by the dispatch API. Check the actual run SHA before
approving the environment.
