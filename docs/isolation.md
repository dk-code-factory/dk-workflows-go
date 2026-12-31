# Isolated service validation

Set the repository's `validation` policy to a mode and an operator-approved
Linux image. The following image was tested with the standalone Go fixture.

```json
{
  "mode": "isolated_and_ci",
  "image": "docker.io/library/golang@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0"
}
```

* `ci_only` denies local validation including test discovery.
* `isolated_and_ci` permits registered local operations within the existing
  workflow profile and requires CI rounds for managed PR development.
* `isolated` permits local-only profiles. Existing workflow CI constraints
  and GitHub merge requirements still apply.

The `validate` permission must also be enabled for any local run. A digest
change requires new admission. Service callbacks cannot supply commands,
environment, image, volumes or source write operations. Interactive workflows
retain their existing native execution path.

## Provisioning

Preload the exact image on a dedicated Linux worker with Docker CLI at
`/usr/bin/docker`, a local Docker daemon and private cgroup v2 namespaces.
Treat access to that daemon as privileged. Keep the coordinator and its
configuration under operator control. Use audited images without declared
volumes, embedded secrets or credentials. The image must provide GNU timeout,
a POSIX shell, cat, mkdir, tar and the selected tools on PATH. The runner
never pulls images and never forwards the host environment. The Docker CLI
runs with a separate empty configuration. Keep credentials outside all
project directories, including untracked files.

Each invocation runs as UID 65534 on a read-only root filesystem without
external network access, Linux capabilities, host mounts or Docker socket. It checks
for two CPUs, 2 GiB of memory and 256 processes before unpacking a bounded
source archive. Writable space consists of a 1 GiB workspace, 64 MiB temporary
directory and 32 MiB shared memory. The controller enforces a two-minute
maximum and an in-container timeout bounds orphaned commands. Metadata has
a shorter controller timeout. Docker removes exited containers. Cancellation
also requests forced removal by a unique name.

Git administrative directories are omitted. Symlinks, ignored files,
common credential filenames and special files block validation. Use clean
worktrees. Sources are checked against the execution evidence before upload.
Results and diagnostics go through the normal bounded execution receipts.
Project writes disappear with the container.

## Verification

```sh
docker pull docker.io/library/golang@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0
DK_TEST_DOCKER=1 go test -count=1 ./internal/workflow -run '^TestDockerValidation$'
```

The offline boundary tests run without Docker. The opt-in test performs
metadata discovery and runs a selected Go test in disposable containers.

## Dependency access

Use a trusted image build to fetch dependencies from the approved registry
and verify the project lockfile. Strip build credentials and publish the
toolchain with the verified cache at `/opt/dkw-cache/data` and its registry
hostname in `/opt/dkw-cache/registry`. Audit the image before approving its
digest. The operator attests the cache provenance by choosing that digest.
The runner checks the registry marker and copies the cache to job-local
temporary storage. Cache misses cannot trigger outbound downloads. Neither
project writes nor a failed build can update the approved image.

Set `validation.cache_registry` to one of the following values. Omit the
field to skip cache import. The pinned image must contain only trusted,
public build inputs because the project can read its filesystem.

| Registry | Cache format |
| --- | --- |
| proxy.golang.org | Go file proxy tree |
| repo.maven.apache.org | Maven local repository |
| registry.npmjs.org | npm cache |
| pypi.org | uv cache or offline wheel directory |
| crates.io | Cargo home |
| api.nuget.org | NuGet global packages |
| center2.conan.io | Conan home |

## Private Alternator fixture

Set `validation.scylla` to true for selected Go tests and registered Go or
Cargo suites requiring Alternator. The runner starts a new single-node
ScyllaDB 2026.4.2 instance for each test operation and waits for its HTTP
health check. The test joins the fixture's private loopback namespace.
No ports are published. Use `ALTERNATOR_ENDPOINT` or
`AWS_ENDPOINT_URL_DYNAMODB` inside the test. AWS variables hold synthetic
fixture values. The database uses developer mode, disposable 1 GiB tmpfs
storage and disabled fsync. Never use it for durable data.

The runner removes the database on completion, startup failure and
cancellation. An independent 180-second lifetime and automatic removal
bound orphaned fixtures after coordinator failure. Preload both the Go
image above and this fixture on a dedicated test daemon for verification.

```sh
docker pull scylladb/scylla@sha256:500bee6112c49bac6d5cd23b56bbd9edc6a9f389c3f41b8910563c8565876be5
DK_TEST_SCYLLA=1 go test -count=1 ./internal/workflow -run '^TestScyllaIsolation$'
```
