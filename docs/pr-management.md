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
