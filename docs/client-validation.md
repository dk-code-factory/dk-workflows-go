# Client validation

Service validation selects an adapter from the exact enrolled repository.
Its manifest checks can withhold operations if the checkout layout changes.
The controller owns the tool and arguments. Repository and model text
cannot add operations. The `validation_policy` tool lists CI targets for
context. CI still runs in the client repository. Configure the
[isolated runner](isolation.md) and preload the approved toolchain and
offline dependencies before local execution.

## Go

The [workspace](https://github.com/scylladb/alternator-client-golang/blob/be487f4771173888e77550c458d76b07135bdf94/go.work)
uses Go 1.26 and the shared, SDK v1 and SDK v2 modules. The
[test workflow](https://github.com/scylladb/alternator-client-golang/blob/be487f4771173888e77550c458d76b07135bdf94/.github/workflows/tests.yml)
selects the version from go.work. Use a toolchain with cgo, a C compiler,
golangci-lint v2 and a populated Go file proxy cache.

| Repository target | Service validation |
| --- | --- |
| make build | go-build compiles all three module trees |
| make check | go-lint runs golangci-lint with .golangci.yml |
| make test-unit | go-suite runs each tree with coverage and the race detector |
| make test-integration | Repository CI owns multi-node networking and certificates |
| make test-release-signing | Repository CI owns release tooling tests |

Use `go-format` to check formatting. For a targeted regression select
the accepted test file relative to the workspace root and its exact test
function. Discovery verifies the active file and signature inside the
container. The workflow must have source scope for the whole workspace,
including shared inputs. Test results require a single matching run and
pass. A single-node HTTP fixture cannot establish coverage of the client's
fixed multi-node IP addresses and TLS ports.

Run the offline catalog test and the opt-in three-module smoke test with
the Go image described in the runner guide.

```sh
go test ./internal/workflow -run '^TestGoWorkspaceCatalog$'
DK_TEST_DOCKER=1 go test -count=1 ./internal/workflow -run '^TestDockerGoWorkspace$'
```

## Java

The [Java workflow](https://github.com/scylladb/alternator-client-java/blob/b0647f526b769e616be33f84445f5827ea446659/.github/workflows/continuous-integration.yml)
uses Temurin 11 and 17 for builds and tests and 25 for lint. Install the
three JDKs under `/opt/dkw/jdk-11`, `/opt/dkw/jdk-17` and
`/opt/dkw/jdk-25`. Include Maven on PATH and configure the
`repo.maven.apache.org` cache with dependencies and plugins. The runner
checks the JDK release file and uses offline batch mode.

For each test JDK, `java-11-compile` or `java-17-compile` covers the
Makefile compile, compile-test and compile-demo targets. The corresponding
`-unit` recipes run Surefire, `-query-plan` selects LazyQueryPlanTest and
`-package` builds without running the test suite. `java-25-lint` checks
the license, formatting and Checkstyle and compiles production and test
sources. `java-25-format` runs only the formatting check. CI owns the
additional documentation, specification and CCM integration stages.

## JavaScript

The [JavaScript workflow](https://github.com/scylladb/alternator-client-javascript/blob/f7416b59585a85ecad77f47a323f7ca78ac8f470/.github/workflows/ci.yml)
uses Node 22 and 24. Install those toolchains under `/opt/dkw/node-22`
and `/opt/dkw/node-24` with npm 11.19.1 and provide the
`registry.npmjs.org` cache. The runner checks both versions before a clean
offline lockfile installation in each disposable container.

Use the `node-22-` and `node-24-` prefixes with `typecheck`, `build`,
`lint`, `unit`, `query-plan` or `package`. Unit tests run Vitest and
the targeted operation selects test/query-plan.test.ts. Packaging uses
a dry run. The full npm verify pipeline, including package consumers,
dependency audit and release policy tests, and CCM-based make test-all
remain CI checks. Local repair defaults to both unit suites in each client.

## Python and native extension

The [Python tests](https://github.com/scylladb/alternator-client-python/blob/c56b4e79039825c91f5bb6faa8c399d7c558e5c1/.github/workflows/ci.yml)
run on 3.10 through 3.14. Provide uv and each interpreter at
`/opt/dkw/python-3.X/bin/python`. Set the cache registry to `pypi.org` and
include all extras in the offline uv cache. Each operation checks the minor
version and runs uv sync with all extras before invoking the selected tool.

Use `python-3.X-compile`, `-unit` or `-query-plan` with the corresponding
version prefix. The unit recipe keeps the client's 70 percent coverage
threshold. Python 3.11 also runs Ruff lint and formatting checks and strict
mypy. `python-package` builds distributions offline. Docker Compose
integration, wheel testing and publication stay in CI.

The [native workflow](https://github.com/scylladb/alternator-client-python/blob/c56b4e79039825c91f5bb6faa8c399d7c558e5c1/.github/workflows/native.yml)
also needs Rust 1.94.1 and PyO3. In the same pinned image supply
`/opt/dkw-cache/native/registry` containing `crates.io` and
`/opt/dkw-cache/native/data` containing a credential-free Cargo home with
the locked crates and Git revision. The native recipes use this separate
cache and run inside native/. Use `native-extension`, `native-format`,
`native-lint`, `native-unit`, `native-conversion-lint` and
`native-conversion`. The conversion and lifecycle tests use embedded
Python. Their feature set is separate from extension-module linking.
The Linux runner does not attest Windows or macOS wheels.

## Rust

The [Rust checks](https://github.com/scylladb/alternator-client-rust/blob/26365b8dd977085ea20b2427217a24c9cc9520ea/.github/workflows/ci.yml)
pin Rust 1.94.1 and rustdoc nightly-2026-06-23. Install both toolchains,
Clippy and rustfmt, and provide the `crates.io` cache. Use `rust-format`,
`rust-check`, `rust-clippy`, `rust-compile-tests`, `rust-release-build` and
`rust-package` for local checks. `rust-discovery` selects the shutdown test
binary. The default test matrix covers library tests, doctests, hermetic
tests, DynamoDB compatibility and native certificate discovery. CI retains
downstream builds, policy checks, release dry runs and CCM/server coverage.

## C++

The [C++ workflow](https://github.com/scylladb/alternator-client-cpp/blob/e0c71662d8f1da239d1a5e2b7b37e881131ff64e/.github/workflows/tests.yml)
uses CMake and CTest. Provide the compiler, CMake, GTest, project libraries
and AWS DynamoDB SDK in the toolchain image. `cpp-build` builds the project,
`cpp-check` treats warnings as errors with AWS disabled and `cpp-install`
checks installation into disposable storage. `cpp-unit` excludes integration
tests and `cpp-query-plan` selects the QueryPlan tests. An empty CTest
selection fails.

Enable the ScyllaDB fixture to include `cpp-integration`. This operation
requires the AWS adapter at configure time and runs
`AwsDynamoDBIntegration.DynamoDBOperationsHttp` against the private HTTP
endpoint. CI owns the full suite including TLS and authorization tests.

## C#

The [C# workflow](https://github.com/scylladb/alternator-client-csharp/blob/f01a790db8782da62c6f234c3e5254eb18bae03d/.github/workflows/continuous-integration.yml)
uses SDK 10.0.x. The library, unit and integration projects currently target
net10.0. The runner selects only declared common frameworks from net8.0,
net9.0 and net10.0. Conditional, inconsistent or unknown declarations block
admission. Install matching reference packs and runtimes and supply the
`api.nuget.org` global packages cache. Restore uses a local empty source
and the preloaded packages.

Use `dotnet-net10.0-build`, `-unit`, `-infrastructure` and `-routing`
with the corresponding framework prefix. `dotnet-format` verifies formatting.
`dotnet-pack` creates an ephemeral release package. CI retains consumer
installation, license checks, CCM provisioning and integration tests.
Packages are never published by validation.

## Container fixture checks

Preload the ScyllaDB image in the isolation guide and the following two
images. The CMake smoke fixture builds a small C++ binary and checks
Alternator health through CTest. The .NET fixture packs a minimal library.
Neither substitutes for client CI.

```sh
docker pull scylladb/scylla-toolchain@sha256:14a537cf3815cfa5147ee780356d31b2dc0c3298a3a20089b88d746d4b66d299
docker pull mcr.microsoft.com/dotnet/sdk@sha256:20ea3ff66cb468380b277c332b64cf816a385e44179a11f43fbd9385de4b0f60
DK_TEST_CPP=1 DK_TEST_DOTNET=1 go test -count=1 ./internal/workflow -run '^TestDocker(CMakeAlternator|DotnetPack)$'
```

The Rust smoke fixture compiles a dependency-free library and runs its unit
test and selected discovery shutdown test in separate offline containers.
It needs no registry cache. The client itself still needs the pinned
dependency cache and additional tools described above.

```sh
docker pull docker.io/library/rust@sha256:cf9dd0ec73e75f827fe59123fff9dc65af1a1c8363c3c31ee8d7f8ad0b6a5fb2
DK_TEST_RUST=1 go test -count=1 ./internal/workflow -run '^TestDockerRustCargo$'
```

### Maven, npm and uv smoke tests

Three [fixture image definitions](../internal/workflow/testdata/containers)
cover JDK 17 with Maven, Node 24 with npm 11.19.1, and Python 3.11 with
uv. Build each Dockerfile using only its containing directory as build
context. Provisioning needs the public base images, npm and Maven Central.
The Java image seeds Maven plugins using a minimal POM. The other projects
have no third-party dependencies. Use a private test registry to assign
digests and preload the resulting images on the Docker host. Supply the
full registry and image name with each digest. Tags alone are rejected.

```sh
DK_TEST_JAVA_IMAGE="$java_digest" \
DK_TEST_NODE_IMAGE="$node_digest" \
DK_TEST_PYTHON_IMAGE="$python_digest" \
go test -count=1 -v ./internal/workflow -run '^TestDocker(JavaCompile|NodeBuild|PythonCompile)$'
```

Check for three passes. An unset variable skips that fixture. The isolated
containers compile Java production and test sources, build and load a Node
module, and check Python bytecode compilation with both valid and broken
source. These fixture images are unsuitable for client jobs that need the
full toolchain matrix, native extensions and locked dependency caches.
