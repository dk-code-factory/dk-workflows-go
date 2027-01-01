# Repository guidance and preferences

## Inspect settings precedence

Run `config scope` to see which repository, parent and user keys supply
settings, in descending priority. Include `--skill` to inspect the effective
options and their sources. The command only reads settings.

```sh
dk-workflows config scope --directory "$checkout" --offline
dk-workflows config scope --repository github.com/example/client --scope repo
dk-workflows config scope --pr "$pr" --skill dk-workflows:dk-ci
```

With a checkout, the command uses the origin and a distinct upstream
remote. Without a configured parent, it queries GitHub for the direct fork
parent unless `--offline` is set. An unavailable lookup returns
`parent_unavailable` and omits the parent. Pass `--upstream` to specify it.
An explicit repository ignores ambient remotes. With no origin, the
checkout path supplies the local identity.

A PR requires a live read. The head repository takes precedence over
the base, with one key for a same-repository PR. A missing head repository
blocks inspection. This inspection does not change the base repository
used for operations or the service's permission checks.

## Inspect instruction sources

Run these commands from the checkout or supply `--directory` or `--checkout`.

```sh
dk-workflows instructions show
dk-workflows instructions list
dk-workflows instructions read --source CONTRIBUTING.md
dk-workflows instructions read --source docs/team.md --discovery
```

Listing shows source selection and availability without file contents.
Both `show` and `list` report readiness. When inspection is incomplete,
`show` exits with an error after printing the report. Use `list` to inspect
the same diagnostics without requiring readiness. Restore missing or unsafe
explicitly included sources before any read, including discovery.
Normal reads require an adopted source. Explicit discovery can inspect a
regular text file in the checkout without adopting it. Host requirements
remain in effect regardless of the repository source policy. Use the
configuration workflow to change selection.

## Maintain scoped preferences

```sh
dk-workflows preferences list
dk-workflows preferences show --preference-id "$id"
dk-workflows preferences render --preference-id "$id"
dk-workflows preferences render
```

Only personal records and records owned by the current repository appear.
The Markdown view preserves the instruction, owner, application modes,
conditions and path exceptions. Managed list and show actions also
return this view as `preferences.markdown`. Keep this output private.

A natural-language `dk-preferences` request uses the read-only
`configuration-agent` role from `dk-config`. Its assignment includes
the resolved preference prompt, saved guidance, the original request,
clarifications and the application modes for new records. The agent
compares additions and edits with
current personal and repository records and selected instructions, including
guidance in subdirectories. The reviewer must cover every source. Resolve
contradictions by answering the clarification with the desired replacement,
narrowing or cancellation. No precedence rule settles an overlap.

Start a top-level `dk-workflows:dk-preferences` request with
`start_workflow` in the target checkout. After the native assessment,
save the blocked workflow ID as `request_id` and the exact
`result.report.proposal` as a private JSON file. Use the same checkout
for the write. Both commit and remove now require this ID.

```sh
dk-workflows preferences commit --request-id "$request_id" --input proposal.json
```

The command rechecks the proposal, catalog revision and governing guidance
under lock. After a stale review, prepare again. After an uncertain result,
inspect the saved IDs before retrying. The lower-level `preferences prepare`
command previews normalized changes. Its output alone cannot authorize
a write. Keep the original workflow and its native receipts available
until you have checked the saved records.

## Repository decisions

The discovery workflow finishes its retained Git revision before advancing
to the current default branch. It preserves open conflicts during verification.
A user resolution applies only while its governing evidence matches.
Discovery and preference review are separate. Updating a preference cannot
settle a decision question.

## Saving conditional preferences for a task

```sh
dk-workflows preferences handoff --repository "$repo" --directory "$checkout" \
  --input request.json --output "$private_dir/preferences-for-review.json"
```

Include `mode` (review or implementation), a `paths` array and the full
`condition_context` used to assess the preferences. The optional
`decisions` array supplies an ID, boolean `applicable`, the matching
`paths` and a nonempty `reason` for each condition you have resolved.

Keep the output outside all repositories. Repeating the command reads
that file and reuses a decision only for the same repository, mode,
matching record and context. An incomplete response lists the pending
conditions and leaves any earlier file alone. Use the returned path only
when `complete` is true. An unchanged handoff retains its original file.
Without `--output`, the command returns the handoff directly.

## Removing preferences and reading saved results

Run `preferences list` for the target repository and request removal
through the preference workflow. For a removal-only proposal, copy its
revision and ordered `changes.remove` array into a private JSON file, for example
`{"revision":3,"ids":["prefer-table-tests","old-format"]}`.

```sh
dk-workflows preferences remove --request-id "$request_id" --input removal.json
dk-workflows preferences render --input saved.json
```

Removal applies the whole list together. A stale revision, unknown ID,
duplicate ID or record owned by another repository blocks the change.
Removing a user preference affects every repository where it applied.

Save the JSON output of list, show, commit or resolve to render it later.
Rendering a file uses the saved records even after changes to the catalog.
Omit `--input` to render the current list or use `--preference-id` for
one current record.

## Checking the result

The writer reads the private catalog back before releasing its locks.
Check `confirmation.revision`, `confirmation.markdown` for changed or
reused records and `confirmation.removed` for deleted IDs. The Markdown
is empty for a removal-only change. The full `records` array remains
available for private catalog inspection. If verification fails, inspect
the current revision and affected IDs before taking further action.

### Recovering an interrupted preference write

Keep the private configuration directory and workflow together. After a
lost response, use the same command, checkout, request ID and unchanged
input. The writer checks the workflow and current guidance again. It
compares the current catalog with the original and expected digests
recorded under `preference-requests` in the configuration directory.

An unfinished write can proceed if the original catalog is still intact.
If the expected catalog is already present, the command verifies it and
returns `recovered: true` without replacing the catalog. A different
catalog, a damaged receipt or a changed review blocks recovery. Inspect
the saved records before preparing any new request. Keep the receipt
even if a later edit supersedes the original result.
