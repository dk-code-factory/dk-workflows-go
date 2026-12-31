# PR management

## Review requests

Run `dk-workflows pr approvers --pr URL --head SHA --directory CHECKOUT` privately.
Use the full published head and a checkout containing the target revision.
Pass publisher invocation options with `--options FILE`. A configured
`review_requests` object returns the exact lists without GitHub access.
Two empty arrays disable automatic requests.

With a null override, discovery checks GitHub identities, pending requests
and previous reviews. It falls back to CODEOWNERS at the target, then the
ten most recent commits per path for up to ten changed files. Custom prompt
overrides and additions require native assessment. A blocked report cannot
be used for publication.

Discovery never sends requests. To use a complete selection in an authorized
standalone publisher request, include both returned arrays and
`selection_digest` in the original `request-review` payload alongside
`pr`, `head`, `base` and `target`. Use the same publisher options.
The publisher checks the selection again before dispatch. Explicitly chosen
recipients can be supplied directly without a selection digest. Both routes
require existing permission and identity checks. Pending operations reconcile
against their retained recipients, even when a reviewer has already responded.

## Standalone descriptions

Run the `dk-workflows:dk-pr-description` skill with a canonical open PR and
a checkout containing its current head and target. The native assignment
includes the published metadata, full UTF-8 diff, commit series, template
from the target and effective drafting options. Use `template` for a specific
repository-relative path. Automatic discovery searches common Markdown
filenames under `.github`, the root and `docs`. Symlinks and missing explicit
templates block drafting.

Review the returned `fields` privately. The workflow checks enabled fields
and protects published Decisions and unrelated Markdown hash-heading
sections. Use the decision workflow for revisions to settled decisions.
For an authorized standalone `edit-pr`, include `description_context` from
the draft alongside the exact reviewed fields and revision pins. This
detects title or body edits made between drafting and dispatch. Existing
manual edit requests can still supply exact fields directly.
