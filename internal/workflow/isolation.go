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

const runnerVersion = "docker-linux-v1"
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
	return value.Map{"path": name, "image": image, "runner": runnerVersion}, nil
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
cd /work/src
tar --no-same-owner -xf -
exec "$@"
`

func containerArgs(name, image, tool string, args []string) []string {
	options := []string{"run", "--name", name, "--rm", "--interactive", "--pull=never", "--read-only", "--network=none", "--no-healthcheck", "--log-driver=none", "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--cgroupns=private", "--cpus=2", "--memory=2g", "--memory-swap=2g", "--pids-limit=256", "--shm-size=32m", "--ulimit=core=0", "--tmpfs=/work:rw,exec,nosuid,nodev,size=1g,mode=1777", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777"}
	for _, v := range isolatedEnvironment() {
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
	name := "dkw-validation-" + tasks.ID()
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", containerArgs(name, image, tool, args)...)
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
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		remove := exec.CommandContext(clean, "/usr/bin/docker", "rm", "-f", name)
		remove.Env = env
		if output, e := remove.CombinedOutput(); e != nil && !strings.Contains(string(output), "No such container: "+name) {
			err = errors.Join(err, errors.New("isolated cleanup unconfirmed"))
		}
	}
	return result, errors.Join(err, ctx.Err())
}
