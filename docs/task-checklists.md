# Task checklists

Add `"checklist": {}` to a task spec to request the standard checklist with
three follow-up checks. The task's role, skill, inputs and selected options
determine extra duties. Workflow completion requires an explicit
`options.completion_plan`. An empty plan selects no finalizers.

For example, this fragment adds a local requirement and allows two checks.

```json
{
  "checklist": {
    "required": true,
    "max_checks": 2,
    "items": [{"id": "offline", "text": "Verify offline replay."}]
  }
}
```

Use the claim ID from `task start` to record the primary result. A complete
primary report can supply every checklist outcome immediately. If it omits
the checklist, the response reserves a round and returns the original claim,
the items and the path to the primary result.

```sh
dk-workflows task start --spec task.json
dk-workflows task record --spec task.json --claim "$claim" --original primary.txt --input primary.json
dk-workflows task inspect --spec task.json
dk-workflows task check --spec task.json --claim "$claim" --round "$round" --original followup.txt --input followup.json
```

The follow-up JSON must include a `checklist` array with every assigned `id`
exactly once. Each item must have `status` set to `completed` with a nonempty
`evidence` array of references, or `unfinished` with a `reason`. Set the
top-level `complete` boolean to true only when every item is complete.
An optional `findings` array contributes to the retained findings.

After interruption, repeat `start` with the same spec to recover a pending
round. Replaying an identical response returns that round's original decision.
A conflicting response is rejected. Exhausting required checks blocks reuse.
Optional checks report omissions and permit reuse of otherwise cacheable
analysis. Changing the checklist alone retains the primary result and
supplemental findings while requesting a new check.

The SDK's `go_checklist` has separate execution evidence requirements.
These contracts cannot be combined. A follow-up cannot replace native
evidence, authorize publication or recover a different assignment.
