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
network access, Linux capabilities, host mounts or Docker socket. It checks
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
