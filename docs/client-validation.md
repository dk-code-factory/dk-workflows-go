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
