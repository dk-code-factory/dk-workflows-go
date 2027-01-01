# Unit and component testing

All automated coverage uses unit or offline component tests. Prefer the smallest
level that can establish the behavior. GitHub and semantic-provider boundaries use
in-memory adapters; tests do not authenticate, install model runtimes, call live
services or spend provider quota.

## Unit tests

Call the production decision or validation function with explicit inputs. Cover
valid results, missing evidence, malformed reports, identity mismatches and
negative decisions with independent table cases. A report-validation test does
not need development admission, a plugin manager, a Git remote, SDK execution,
commit preparation or publication.

Examples include `feedbackAssessment`, `feedbackBinding`,
`validateFinalizerVerification`, `validateDescriptionFields`,
`validateControllerFinalizer`, `feedbackPayloadMatches`, `verifyFixReport` and
`diagnosisKinds`. Commit-policy shape/default cases call `parseCommitRules`
directly. Assessment report parsing and policy/scope/native-evidence checks call
`parseReport` and `validateDecisionAssessment` without SDK or store fixtures.
Production controllers call these same functions.

## Component tests

Exercise a controller, managed worker, proof service, store or adapter through its
actual interface. Replace its external collaborators with fakes that return
explicit responses and record calls. Assert both the result and the actions that
must not occur after refusal. Do not implement a second controller in the fake.

The feedback coordinator takes assessment and verification collaborators. Its
tests verify source-specific task identities, selected instructions and bindings,
independent verification, actionable findings and private reply omission without
creating a development request or PR. The proof-service fixture uses the actual
managed store, captures and receipt validation with an in-memory semantic worker.
It checks reopen/reuse, immutable originals, retained allowances, scoped freshness
and mismatched producer/verifier proofs directly. It uses current PR metadata
from a fake API to check that a description edit refreshes its proof while an
unchanged reply keeps its original proof. The publication fixture checks that
the refreshed description preserves the external edit and that the existing
reply is not sent again.

Test SDK callback failures through `SDKWorker` with an injected backend and
tool. Managed broker tests separately check that rejected file effects do not
enter the effect journal.

Real temporary files, local Git repositories and child processes belong in the
component that owns those contracts. For example, the publication journal tests
uncertain sends with a fake publisher; the Git adapter tests actual ancestry and
index behavior; the process adapter tests cancellation and child cleanup. These
checks remain necessary to establish effects that an in-memory fake cannot prove.
Controller regression fixtures may assemble these local components when the
assertion crosses a durable boundary. Do not use that setup for a pure decision
already covered at the unit level.

Native process/tool shims use the checked-in executable source in
`internal/testfixture/testdata/nativefixture/main.go`. The helper compiles it once
per source, build flags and native Go toolchain/target into
`$(go env GOCACHE)/dk-workflows-native-fixtures/v1`. Existing CI Go-cache storage
also retains these binaries. Concurrent test processes share a build lock;
incomplete or damaged entries rebuild. Each test receives a separate executable
copy and adjacent JSON configuration with its own temporary paths. A test can
replace its copy without changing the cached binary or another fixture.
`GOCACHE=off` disables persistent fixture reuse.

Precompile the helper before running selected tests:

```sh
go test -count=1 -run '^TestNativeFixtureExecutable$' ./internal/testfixture
```

Cache hits still run every subprocess assertion. Actual project compilation and
selected Go tests performed by the validation broker retain their normal behavior.

Commit preparation retains a component regression proving invalid configured
policy blocks effects. Assessment component regressions retain malformed-report
and mismatched-scope cases that prove no assessment is stored and source bytes
remain unchanged after a refused write.

The former full-development cases for finalizer verification, reply-versus-address
identity, proof restart/freshness and separate resolution permission now live in
`finalizer_validation_test.go`, `feedback_component_test.go`,
`finalizer_proof_component_test.go`, `feedback_policy_component_test.go`,
`feedback_payload_test.go` and `internal/publication/permissions_test.go`.
Publication reply/resolution and uncertain-send recovery also remain covered in
`internal/publication/threads_test.go` and `journal_test.go`.

## Parallel execution

Every top-level test participates in Go's parallel scheduler. Independent table
cases also call `t.Parallel()` and own their fixtures. A stateful component's
ordered actions, such as send/interruption/reopen/reconcile, remain ordered within
that component test. Do not parallelize operations that intentionally share the
same damaged manifest, held lock or recovery history.

A test that changes the process environment runs in an isolated test process.
Its parent takes a parallel slot and starts the child; the child owns its private
environment and never calls `t.Parallel()` before `t.Setenv`. Workflow tests use
`runParallelComponentProcess` for this pattern. All component stores and checkout
files remain temporary and local to the owning test.

`TestTestsRunInParallel` requires a direct `t.Parallel()` call on each top-level
test's own `*testing.T` parameter, including platform and build-tagged test files.
A call in a subtest, closure, arbitrary condition, goroutine or deferred statement
does not satisfy the parent. The existing `!testprocess.IsChild()` gate and
workflow `runParallelComponentProcess` early-return pattern are allowed for
isolated components. `TestMain`, benchmarks, fuzz targets and fixture directories
are excluded. Violations report the test name and source location.

Run the checker without executing component fixtures:

```sh
go test -count=1 -run '^TestTestsRunInParallel$' .
```

`TestUnitAndComponentTestArchitecture` rejects direct live SDK/GitHub adapter
construction in test code. Both checks run in the normal suite. CI runs the full
platform inventory once across parallel shards and reconciles their manifests;
unit and component tests are not hidden behind an opt-in or a short-test flag.

A pull request uses ten test runners and a concurrent push to main uses
eight. Each run also has one archive job. Together they fit a 20-runner pool
before coverage reconciliation, which waits for its own test shards.
Other workloads can still cause queues. Release jobs keep four shards on
each requested native platform.

In [PR #585's CI run](https://github.com/dk-code-factory/dk-workflows-go/actions/runs/53186013548),
the last two shards started 120 and 160 seconds after the first. Reassigning
the same 71 command groups from twelve to ten runners using the recorded
durations increased the estimated longest test load from 211 to 237 seconds.
That estimate excludes setup and queue time.

Shard zero can save the initial Go compilation cache. Siblings only restore
it. Cache keys separate runner OS image, architecture, Go version, build
mode (test, race or release) and module inputs. Go recompiles changed source
and CI runs every selected test with `-count=1`. A new dependency graph or
toolchain starts a fresh baseline.

CI assigns whole command groups to runners by estimated duration, using the
advisory timings in `scripts/ci-test-durations.json`. The table records its source
run and profile; groups without a matching timing use a fixed fallback. Timings never
select tests or change command bounds. The native Cargo probe still runs first
on shard zero. Every manifest records the deterministic group assignment, and
reconciliation checks that every group ran exactly once on its assigned shard.
The current hints come from Linux race checks and remain advisory for nonrace
assignment; they do not establish measured nonrace durations. Refresh the hints
from completed successful runs when test costs change.

Regular PR, main, nightly, manual CI and compatibility runs execute the complete
Linux inventory without the race detector. The Release workflow enables
`run-race` on the shared CI workflow and requires the complete race inventory on
every selected native platform before publication. Both profiles retain shard
manifest reconciliation. The isolated runner fixture also checks race-profile
argument handling without running the project suite under the race detector.

```sh
go test -race -count=1 -timeout=50m -parallel=8 ./...
go vet ./...
go mod verify
```

On larger hosts the workflow race tests default to eight parallel tests, matching
Linux race CI. An explicit `-parallel` still takes precedence. The full local
inventory runs in one invocation, so its overall timeout allows for all the
groups that CI distributes across separate jobs. Instrumented development
fixtures wait for the workflow lock and reserve five seconds for cleanup.
These test settings leave workflow and provider deadlines unchanged.

For focused feedback development:

```sh
go test -race -count=1 -parallel=8 \
  -run 'Test(FeedbackCoordinator|FeedbackAssessment|FeedbackPayload|FeedbackReplyPolicy|FeedbackRequiredCapability|FinalizerProof|FinalizerVerification|DescriptionFields|ControllerFinalizerProof|RestrictedLeafComponent)' \
  ./internal/workflow
```

Offline adapter tests establish the Go-side contract. They do not establish how a
remote provider will behave or claim measured API-dollar savings.

## Live acceptance

The [opt-in live fixture driver](https://github.com/dk-code-factory/dk-workflows-go/tree/main/scripts/live-fixture)
is designed to exercise the actual Codex and Claude SDK paths, brokered Go validation, GitHub CI and
publication recovery, and scoped flake and integration evidence. See its
inventory for verification status and its runbook for dedicated fixtures and
explicit per-run authorization. Current automated checks do not run live scenarios.
