package workflow

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const runnerVersion = "docker-linux-v3"
const isolatedRoot = "/work/src"

type isolatedTree struct{}

func isolationImage(g servicepolicy.Gate) (string, error) {
	p, err := g.Current()
	if err != nil {
		return "", err
	}
	if !p.Permissions["validate"] || (p.Validation != "isolated" && p.Validation != "isolated_and_ci") {
		return "", errors.New("service local validation denied")
	}
	if p.Image == "" {
		return "", errors.New("service validation requires an isolated executor with a pinned image")
	}
	return p.Image, nil
}

func isolatedTool(g servicepolicy.Gate, recipe projectCommand) (value.Map, error) {
	image, err := isolationImage(g)
	if err != nil {
		return nil, err
	}
	name, _, err := recipe.arguments()
	if err != nil {
		return nil, err
	}
	policy, err := g.Current()
	if err != nil {
		return nil, err
	}
	tool := value.Map{"path": name, "image": image, "runner": runnerVersion}
	if recipe.client != nil {
		tool["runtime"] = recipe.client.runtime
	}
	if g.Repository() == goClient {
		tool["workspace"] = true
	}
	if policy.Registry != "" {
		tool["cache_registry"] = policy.Registry
		if tool["runtime"] == "rust-native" {
			if policy.Registry != "pypi.org" {
				return nil, errors.New("native extension requires the dual Python and Cargo cache")
			}
			tool["cache_registry"] = "crates.io"
		}
	}
	if policy.Scylla && recipe.usesScylla() {
		tool["fixture"] = scyllaImage
	}
	return tool, nil
}

func isolatedEnvironment() []string {
	return []string{"HOME=/work/home", "TMPDIR=/work/tmp", "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0", "GOCACHE=/work/cache", "GOMODCACHE=/work/modules", "CARGO_NET_OFFLINE=true", "CARGO_TARGET_DIR=/work/target", "RUSTUP_AUTO_INSTALL=0"}
}

// Only regular, nonignored project sources enter the tar stream. An ignored
// input would make the execution tree differ from the admission evidence.
func isolatedArchive(ctx context.Context, dir string) (*bytes.Buffer, error) {
	tree, err := projectInputTree(ctx, dir)
	if err != nil {
		return nil, err
	}
	if expected, ok := ctx.Value(isolatedTree{}).(string); ok && value.MustDigest(tree) != expected {
		return nil, errors.New("isolated project changed after admission")
	}
	for _, resource := range tree.Resources {
		if value.Obj(resource)["kind"] == "symlink" {
			return nil, errors.New("isolated validation requires regular sources")
		}
	}
	listed, err := tasks.Git(ctx, dir, "-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, name := range strings.Split(string(listed), "\x00") {
		allowed[name] = true
	}
	var buf bytes.Buffer
	archive := tar.NewWriter(&buf)
	for _, name := range tree.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		base := strings.ToLower(filepath.Base(name))
		if !allowed[name] || !filepath.IsLocal(name) || base == ".env" || strings.HasPrefix(base, ".env.") || base == ".netrc" || base == ".npmrc" || base == ".git-credentials" || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem") {
			return nil, errors.New("private or ignored project input cannot enter isolated validation")
		}
		path := filepath.Join(dir, name)
		physical, err := filepath.EvalSymlinks(path)
		if err != nil || physical != path {
			return nil, errors.New("isolated source path changed")
		}
		data, mode, err := storage.ReadRegular(path, 8<<20)
		resource := value.Obj(tree.Resources[name])
		if err != nil || value.Hash(data) != resource["sha256"] || uint32(mode) != resource["mode"] {
			return nil, errors.New("isolated source changed")
		}
		if err = archive.WriteHeader(&tar.Header{Name: name, Mode: int64(mode.Perm()), Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err = archive.Write(data); err != nil {
			return nil, err
		}
	}
	return &buf, archive.Close()
}

// This constant runs inside the pinned image. No project or model text is
// interpolated. Refuse to unpack sources unless cgroup v2 limits took effect.
const bootstrap = `
test "$(cat /sys/fs/cgroup/memory.max)" = 2147483648
test "$(cat /sys/fs/cgroup/pids.max)" = 256
test "$(cat /sys/fs/cgroup/cpu.max)" = "200000 100000"
mkdir /work/src /work/home /work/tmp
if [ -n "${DK_CACHE_REGISTRY:-}" ]; then
 cache=/opt/dkw-cache
 if [ "$DK_RUNTIME" = rust-native ]; then cache=/opt/dkw-cache/native; fi
 test "$(cat "$cache/registry")" = "$DK_CACHE_REGISTRY"
 test -d "$cache/data"
 cp -R "$cache/data" /work/dependencies
 chmod -R u+rwX /work/dependencies
fi
cd /work/src
tar --no-same-owner -xf -
case "$DK_RUNTIME" in
 cpp|cpp-tests|cpp-warnings|cpp-integration)
  case "$DK_RUNTIME" in
   cpp-warnings) cmake -S . -B build "-DCMAKE_CXX_FLAGS=-Wall -Wextra -Werror" -DALTERNATOR_CLIENT_CPP_ENABLE_AWS=OFF ;;
   cpp-integration)
    test "$ALTERNATOR_ENDPOINT" = http://127.0.0.1:8000
    export ALTERNATOR_CLIENT_CPP_NODE=127.0.0.1 ALTERNATOR_CLIENT_CPP_HTTP_PORT=8000 ALTERNATOR_CLIENT_CPP_RUN_INTEGRATION=1
    cmake -S . -B build -DALTERNATOR_CLIENT_CPP_ENABLE_AWS=ON -DALTERNATOR_CLIENT_CPP_REQUIRE_AWS=ON ;;
   *) cmake -S . -B build -DALTERNATOR_CLIENT_CPP_REQUIRE_AWS=OFF ;;
  esac
  case "$DK_RUNTIME" in cpp-tests|cpp-integration) cmake --build build --parallel 2 ;; esac
  ;;
 dotnet)
  export DOTNET_CLI_HOME=/work/home DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1
  dotnet --version | grep -q '^10[.]0[.]'
  mkdir /work/empty
  for project in ScyllaDB.Alternator.csproj UnitTests/ScyllaDB.Alternator.Test.csproj IntegrationTests/ScyllaDB.Alternator.Test.csproj; do
   dotnet restore "$project" --source /work/empty -p:NuGetAudit=false
  done
  ;;

 python-3.10|python-3.11|python-3.12|python-3.13|python-3.14)
  export UV_PYTHON=/opt/dkw/$DK_RUNTIME/bin/python UV_PYTHON_DOWNLOADS=never UV_OFFLINE=1
  test "$("$UV_PYTHON" -I -c 'import sys;print("%d.%d"%sys.version_info[:2])')" = "${DK_RUNTIME#python-}"
  uv sync --offline --all-extras
  ;;
 rust-1.94.1|rust-native)
  export RUSTUP_TOOLCHAIN=1.94.1 RUSTDOC_TOOLCHAIN=nightly-2026-06-23
  rustc --version | grep -q '^rustc 1[.]94[.]1 '
  if [ "$DK_RUNTIME" = rust-native ]; then
   export PYO3_PYTHON=/opt/dkw/python-3.11/bin/python
   cd native
  fi
  ;;
 jdk-11|jdk-17|jdk-25)
  export JAVA_HOME=/opt/dkw/$DK_RUNTIME
  export PATH=$JAVA_HOME/bin:$PATH
  grep -q "^JAVA_VERSION=\"${DK_RUNTIME#jdk-}\.[0-9]" "$JAVA_HOME/release"
  ;;
 node-22|node-24)
  export PATH=/opt/dkw/$DK_RUNTIME/bin:$PATH
  test "$(node -p 'process.versions.node.split(".")[0]')" = "${DK_RUNTIME#node-}"
  test "$(npm --version)" = "11.19.1"
  npm ci --offline --no-audit --no-fund
  ;;
 "") ;;
 *) exit 1 ;;
esac
exec "$@"
`

func containerArgs(name, image, tool string, args []string, registry, fixture string, workspace bool, runtime string) []string {
	options := []string{"run", "--name", name, "--rm", "--init", "--interactive", "--pull=never", "--read-only", "--network=none", "--no-healthcheck", "--log-driver=none", "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--cgroupns=private", "--cpus=2", "--memory=2g", "--memory-swap=2g", "--pids-limit=256", "--shm-size=32m", "--ulimit=core=0", "--tmpfs=/work:rw,exec,nosuid,nodev,size=1g,mode=1777", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777"}
	environment := append(isolatedEnvironment(), "DK_CACHE_REGISTRY=", "DK_RUNTIME="+runtime)
	if workspace {
		environment = append(environment, "GOWORK=/work/src/go.work", "CGO_ENABLED=1")
	}
	if registry != "" {
		environment = append(environment, cacheEnvironment(registry)...)
	}
	if fixture != "" {
		for i, v := range options {
			if v == "--network=none" {
				options[i] = "--network=container:" + fixture
			}
		}
		environment = append(environment, "ALTERNATOR_ENDPOINT=http://127.0.0.1:8000", "AWS_ENDPOINT_URL_DYNAMODB=http://127.0.0.1:8000", "AWS_EC2_METADATA_DISABLED=true", "AWS_ACCESS_KEY_ID=fixture", "AWS_SECRET_ACCESS_KEY=fixture", "AWS_DEFAULT_REGION=us-east-1")
	}
	for _, v := range environment {
		options = append(options, "--env", v)
	}
	options = append(options, "--entrypoint=/usr/bin/timeout", image, "-k", "1s", "115s", "/bin/sh", "-ec", bootstrap, "runner", tool)
	return append(options, args...)
}

func isolatedProcess(parent context.Context, gate servicepolicy.Gate, dir string, recipe projectCommand, expected value.Map, stdout, stderr io.Writer) (result projectProcessResult, err error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	result.Exit = -1
	result.Tool, err = isolatedTool(gate, recipe)
	if err != nil {
		return result, err
	}
	if expected != nil && !value.Equal(expected, result.Tool) {
		return result, errors.New("isolated tool changed")
	}
	tool, args, err := recipe.arguments()
	if err != nil {
		return result, err
	}
	result.Arguments = args
	image := value.String(result.Tool["image"])
	env := []string{"HOME=/var/empty", "DOCKER_CONFIG=/var/empty/dk-workflows-docker", "PATH=/usr/bin:/bin"}
	inspect := exec.CommandContext(ctx, "/usr/bin/docker", "image", "inspect", "--format", "{{.Os}} {{len .Config.Volumes}}", image)
	inspect.Env = env
	info, err := inspect.Output()
	if err != nil || string(info) != "linux 0\n" {
		return result, errors.New("isolated Linux image unavailable or declares volumes")
	}
	input, err := isolatedArchive(ctx, dir)
	if err != nil {
		return result, err
	}
	if _, err = isolationImage(gate); err != nil {
		return result, err
	}
	fixture := ""
	if result.Tool["fixture"] == scyllaImage {
		fixture = "dkw-scylla-" + tasks.ID()
		defer func() { err = errors.Join(err, removeContainer(env, fixture)) }()
		if err = startScylla(ctx, env, fixture); err != nil {
			return result, err
		}
		if _, err = isolationImage(gate); err != nil {
			return result, err
		}
	}
	name := "dkw-validation-" + tasks.ID()
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", containerArgs(name, image, tool, args, value.String(result.Tool["cache_registry"]), fixture, isGoWorkspace(ctx), value.String(result.Tool["runtime"]))...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, stdout, stderr
	cmd.WaitDelay = time.Second
	if err = cmd.Start(); err != nil {
		return result, err
	}
	result.Started = true
	err = cmd.Wait()
	result.Joined = true
	result.Deadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
	result.Canceled = errors.Is(ctx.Err(), context.Canceled)
	if cmd.ProcessState != nil {
		result.Exit = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		err = errors.Join(err, removeContainer(env, name))
	}
	return result, errors.Join(err, ctx.Err())
}

func removeContainer(env []string, name string) error {
	clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	remove := exec.CommandContext(clean, "/usr/bin/docker", "rm", "-fv", name)
	remove.Env = env
	if output, e := remove.CombinedOutput(); e != nil && !strings.Contains(string(output), "No such container: "+name) {
		return errors.New("isolated cleanup unconfirmed")
	}
	return nil
}

const scyllaImage = "scylladb/scylla@sha256:500bee6112c49bac6d5cd23b56bbd9edc6a9f389c3f41b8910563c8565876be5"

func (p projectCommand) usesScylla() bool {
	switch p.recipe {
	case "go-test", "go-suite", "cargo-suite", "cpp-integration":
		return true
	}
	return false
}

func startScylla(parent context.Context, env []string, name string) error {
	ctx, cancel := context.WithTimeout(parent, 40*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, "/usr/bin/docker", "run", "--rm", "--detach", "--name", name, "--log-driver=none", "--no-healthcheck",
		"--pull=never", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--tmpfs", "/var/lib/scylla:rw,nosuid,nodev,size=1g,uid=998,gid=1000", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--cpus=2", "--memory=2g", "--memory-swap=2g", "--pids-limit=256", "--user", "998:1000", "--entrypoint", "/usr/bin/timeout", scyllaImage, "-k", "5s", "180s", "/usr/bin/scylla", "--developer-mode", "1", "--overprovisioned", "--smp=1", "--memory=384M", "--listen-address", "127.0.0.1", "--rpc-address", "127.0.0.1", "--alternator-address", "127.0.0.1", "--alternator-port", "8000", "--alternator-write-isolation", "always", "--unsafe-bypass-fsync=1", "--options-file=/etc/scylla/scylla.yaml")
	run.Env = env
	if err := run.Run(); err != nil {
		return errors.Join(errors.New("unable to start private ScyllaDB fixture"), ctx.Err())
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			probe := exec.CommandContext(ctx, "/usr/bin/docker", "exec", name, "/usr/bin/curl", "--noproxy", "*", "--fail", "--silent", "--max-time", "2", "http://127.0.0.1:8000/")
			probe.Env = env
			if out, err := probe.Output(); err == nil && strings.TrimSpace(string(out)) == "healthy: 127.0.0.1:8000" {
				return nil
			}
		}
	}
}

func cacheEnvironment(registry string) []string {
	env := []string{"DK_CACHE_REGISTRY=" + registry}
	switch registry {
	case "proxy.golang.org":
		return append(env, "GOPROXY=file:///work/dependencies")
	case "repo.maven.apache.org":
		return append(env, "MAVEN_OPTS=-Dmaven.repo.local=/work/dependencies")
	case "registry.npmjs.org":
		return append(env, "npm_config_cache=/work/dependencies", "npm_config_offline=true")
	case "pypi.org":
		return append(env, "UV_OFFLINE=1", "UV_CACHE_DIR=/work/dependencies", "PIP_NO_INDEX=1", "PIP_FIND_LINKS=/work/dependencies")
	case "crates.io":
		return append(env, "CARGO_HOME=/work/dependencies")
	case "api.nuget.org":
		return append(env, "NUGET_PACKAGES=/work/dependencies")
	case "center2.conan.io":
		return append(env, "CONAN_HOME=/work/dependencies")
	}
	return nil
}
