# Repository guidance and preferences

## Inspect instruction sources

Run these commands from the checkout or supply `--directory`.

```sh
dk-workflows instructions list
dk-workflows instructions read --source CONTRIBUTING.md
dk-workflows instructions read --source docs/team.md --discovery
```

Listing shows source selection and availability without file contents.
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
conditions and path exceptions. Keep this output private.

A natural-language `dk-preferences` request compares additions and edits with
current personal and repository records and selected instructions, including
guidance in subdirectories. The reviewer must cover every source. Resolve
contradictions by answering the clarification with the desired replacement,
narrowing or cancellation. No precedence rule settles an overlap.

Use the returned proposal intact for explicit admission.

```sh
dk-workflows preferences commit --input proposal.json
```

The command rechecks the proposal, catalog revision and governing guidance
under lock. After a stale review, prepare again. After an uncertain result,
inspect the saved IDs before retrying. The lower-level `preferences prepare`
command remains available for manually reviewed changes. It requires the
operator to check contradictions. To remove records include their stable IDs
in the `remove` list and commit the resulting revision-bound proposal.

## Repository decisions

The discovery workflow finishes its retained Git revision before advancing
to the current default branch. It preserves open conflicts during verification.
A user resolution applies only while its governing evidence matches.
Discovery and preference review are separate. Updating a preference cannot
settle a decision question.
