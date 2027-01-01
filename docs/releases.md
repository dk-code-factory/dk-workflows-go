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

## C++ and C# release PRs

Use the same plan fields and stable version syntax. The controller removes
the leading v for the branch and project file. Select a version at least as
high as the development version. A reviewed `open_approval` goes into
`approval` with action `open`, source and explicit version. This creates an
upstream branch, a single version commit based on main and a ready PR.
Preparation, push, PR creation and readiness permissions are required.
Repeat the identical request to resume verified steps. A lost native response
blocks replay. Keep the original journal for investigation.

Once validation passes, include the returned numeric `pull` and the selected
`method` with action `plan` and the original version and review fields.
Use an explicit merge policy plus publication permission. Review the exact
merge proof including current checks, approvals, protected environment and
C# validation package metadata. Submit the resulting `publication_approval`
with action `publish` only when publication is authorized. The merge uses
the configured GitHub queue where applicable. Queue admission does not
establish landing. Check `status` with repository, version and pull.

After a failed merge-triggered run, `recovery-plan` uses the same three
identifiers. A skipped publication job on the first attempt with no matching
tag or release can use the existing merged-PR workflow. For C# a failed
publication job, existing tag, absent GitHub release and available history
artifact allow the dedicated notes recovery workflow only. Verify the NuGet
publication and signed history independently before approving it. Submit
`recover` with a separate `recovery_approval` as the approval and a decision
source. Unknown run identity, possible partial uploads and ambiguous sends
require manual investigation. Never delete receipts or force-update tags.

## Verifying publication

Poll `status` with the same version and repository, also supplying the PR
number for C++ and C#. A landed PR, successful queue entry or successful
dispatch alone is insufficient. Use `verify` with the same identifiers to
recheck the successful run, annotated tag verification reported by GitHub,
published stable release, asset metadata and registry downloads. The first
verification receipt stays in the repository's operations directory.
Subsequent checks must reproduce it. A missing receipt after an interruption
can be generated again by the read-only verification operation.

| Client | Additional checks |
| --- | --- |
| Go | All module tags share the root commit. Fetch each version and zip from proxy.golang.org. |
| Java | Compare Maven Central jar digest with the GitHub release asset. |
| JavaScript | Check the scoped package, tarball and npm integrity metadata. |
| Python | Check the expected wheel and source archive against PyPI digests. |
| Rust | Check the non-yanked crate against the crates.io checksum. |
| C# | Fetch the exact version from NuGet and check the signed release tree against the landing. |
| C++ | Require an immutable GitHub release and matching signed release tree. |

Java and C# tags omit the leading v. Keep the v in service requests.
Registry checks use direct public HTTPS without installation credentials.
Allow up to ten minutes for a release request. Registry responses are bounded
to 4 MiB of metadata and 64 MiB per archive. The verifier checks package
format signatures and records SHA-256 digests without installing packages.
Go and NuGet use the registry download as the initial digest baseline.
These checks rely on GitHub for tag signature verification and the approved
workflows for signer identity and build provenance. Inspect signing evidence
before accepting a release. Delayed registry visibility should be handled by
repeating verification only. Never redispatch to resolve missing evidence.
