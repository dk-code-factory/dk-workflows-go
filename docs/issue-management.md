# GitHub issue management

## Draft

Use a repository checkout and a private directory for inputs and outputs.
The issue author reads repository guidance, the committed template at HEAD
and any existing issue. It drafts locally. PR approval cannot authorize an
issue write.

```json
{
  "id": "draft-update-delay",
  "invocation": {
    "skill": "dk-workflows:dk-issue",
    "instructions": "Describe the observed update delay and preserve the supplied timing constraints."
  },
  "inputs": {"issue": {}}
}
```

```sh
dk-workflows run --runtime "$runtime" --repository github.com/o/r --input draft.json
```

An empty issue selector requests a new issue. To edit, set
`inputs.issue.number` to an existing open issue number. Put any explicit
`labels` or `assignees` in the selector. Explicit lists replace defaults,
including an explicit empty list. On edits, configured metadata extends
existing values unless an explicit list overrides it. Requested labels
and assignees must exist in the repository.

When multiple templates exist, select a committed repository-relative
`template` in invocation options. With no template, the author uses the
configured fallback sections. The draft context includes the bundled
[issue field guide](../upstream/runtime/dk-issue/references/field-schema.md).
Repository templates and maintainer conventions take precedence. Changes
to the guide invalidate unsubmitted drafts. Reconcile uncertain writes
using their original operation before preparing another change.

To inspect the source or draft manually,
use `dk-workflows issue context --repository github.com/o/r --input selector.json`.
The selector file holds just the issue object. Use the same checkout,
repository and invocation options (`--options`) at preparation.

## Review and publish

Retain the draft report's `issue_change` object as `change.json`. It contains
`issue`, the opaque `context` fingerprint and `fields` with only `title` and
`body`. Review the user constraints, evidence and public wording.

```sh
dk-workflows issue prepare --repository github.com/o/r --input change.json
```

Preparation records a private operation. Check its exact target, title,
body and metadata. Only after explicit authorization, provide the action,
request hash and source of that decision in a separate approval file.

```json
{
  "action": "create-issue",
  "request_hash": "<request_hash from preparation>",
  "approved": true,
  "source": "<reference to the user decision>"
}
```

Use `update-issue` for edits. The source is an operator-supplied reference.
Keep it private. The authenticated actor needs issue management access.

```sh
dk-workflows issue publish --repository github.com/o/r --operation "$operation" --input approval.json
dk-workflows issue reconcile --repository github.com/o/r --operation "$operation"
```

Reconciliation only reads GitHub. It verifies the actor, issue identity,
fields and metadata. A lost creation response requires a unique match
among issues by that author. Ambiguity stays pending. Resume the original
operation to avoid duplicates. The preflight and readback checks cannot
eliminate concurrent edits between the last read and GitHub's write.

For development, pass the verified issue URL as the source of a separate
[development request](development-workflow.md). That admission independently
checks the repository, issue number and source version.
