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

## Review budgets

A retained run starts with up to five review cycles, one retry per task and
cycle, five CI repairs per cycle and three CI reruns per head. Set
`options.process_limits` in the spec to lower any of these ceilings.

```json
{"review_cycles":2,"retries_per_task":0,"ci_repairs_per_cycle":1,"ci_reruns_per_head":1}
```

Use `task start --run RUN --cycle CYCLE` with the task spec. Use `--retry`
for a retry in the same cycle, `--ci-repair` for a repair or
`--ci-rerun --head SHA` for a rerun reservation. CI work uses an existing
cycle or cycle zero when omitted. These flags reserve allowance only.

After all review cycles have been used, the coordinator may record an explicit
user grant with `task continue --spec task.json --run RUN --input grant.json`.
The coordinator must verify the authorization and its source. A locally
recorded grant does not authenticate the user. A grant file looks like this.

```json
{"request_id":"msg-101","authorization":"Allow one additional review cycle","source":"conversation/101","cycles":1}
```

Use the original request ID for retries. The same grant can be replayed
without adding cycles twice. A grant adds one to five cycles (default five)
and leaves claims, completed results and CI and retry spending unchanged.
A linked development PR shares the original repository's allowance.
