package workflow

import (
	"context"
	"debug/elf"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// projectCommand is private controller output. Its closed recipe switch owns
// executable and argv together; neither configuration nor a model can supply
// command bytes, classify a command, or select an interpreter/wrapper fallback.
type projectCommand struct {
	client *clientRecipe
	recipe string
	test   config.GoTestSelection
	files  []string
}

func (p projectCommand) arguments() (string, []string, error) {
	if p.client != nil {
		return p.client.tool, append([]string{}, p.client.args...), nil
	}
	pkg := "./" + filepath.ToSlash(filepath.Dir(p.test.Path))
	if pkg == "./." {
		pkg = "."
	}
	switch p.recipe {
	case "go-metadata":
		if err := p.test.Validate(); err != nil {
			return "", nil, err
		}
		return "go", []string{"list", "-e", "-json", "-deps", "-test", "-mod=readonly", pkg}, nil
	case "go-test":
		if err := p.test.Validate(); err != nil {
			return "", nil, err
		}
		return "go", []string{"test", "-json", "-count=1", "-vet=off", "-mod=readonly", "-p=1", "-timeout=90s", "-run", "^" + p.test.Name + "$", pkg}, nil
	case "go-build":
		return "go", []string{"build", "-mod=readonly", "-p=1", "-o", os.DevNull, "./..."}, nil
	case "go-suite":
		return "go", []string{"test", "-json", "-count=1", "-vet=off", "-mod=readonly", "-p=1", "-timeout=90s", "./..."}, nil
	case "go-format":
		if len(p.files) == 0 || len(p.files) > 4096 {
			return "", nil, errors.New("formatter requires bounded Go source evidence")
		}
		args := []string{"-l"}
		for _, path := range p.files {
			if filepath.IsAbs(path) || !strings.HasSuffix(path, ".go") || strings.HasPrefix(path, "-") || filepath.ToSlash(filepath.Clean(path)) != path || strings.HasPrefix(path, "../") {
				return "", nil, errors.New("invalid formatter source")
			}
			args = append(args, "./"+path)
		}
		return "gofmt", args, nil
	case "go-lint":
		return "go", []string{"vet", "-mod=readonly", "-p=1", "./..."}, nil
	case "cargo-build":
		return "cargo", []string{"build", "--offline", "--locked", "--all-targets"}, nil
	case "cargo-suite":
		return "cargo", []string{"test", "--offline", "--locked", "--all-targets"}, nil
	default:
		return "", nil, errors.New("unregistered project command recipe")
	}
}

// Native executable identity rejects shell aliases, script shims and symlink
// ambiguity. Dependencies and project test/build code remain trusted project
// code; the broker is an authority boundary, not an OS sandbox for that code.
func projectToolIdentity(ctx context.Context, path string) (value.Map, error) {
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	physical, err = filepath.Abs(physical)
	if err != nil {
		return nil, err
	}
	if !utf8.ValidString(physical) {
		return nil, errors.New("native tool path must be valid UTF-8")
	}
	info, err := os.Stat(physical)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 || info.Size() > 256<<20 {
		return nil, errors.New("project tool must be a bounded native executable")
	}
	digest, size, err := storage.HashRegular(ctx, physical, 256<<20, func(reader io.ReaderAt) error {
		// Header classification and hashing use the same no-follow descriptor.
		// Replacement or modification during either inspection rejects identity.
		native := false
		if file, err := elf.NewFile(reader); err == nil {
			native = file.Type == elf.ET_EXEC || file.Type == elf.ET_DYN
		}
		if !native {
			if file, err := macho.NewFile(reader); err == nil {
				native = file.Type == macho.TypeExec
			} else if fat, err := macho.NewFatFile(reader); err == nil {
				// NewFatFile requires at least one image and checks that all
				// images share the same Mach-O type.
				native = fat.Arches[0].Type == macho.TypeExec
			}
		}
		if !native {
			return errors.New("project tool scripts and interpreter wrappers are forbidden")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return value.Map{"path": physical, "sha256": digest, "size": size, "os": runtime.GOOS, "architecture": runtime.GOARCH}, nil
}

type projectProcessResult struct {
	Tool            value.Map
	Arguments       []string
	Exit            int
	Started, Joined bool
	Deadline        bool
	Canceled        bool
}

// projectProcessObservationKey is a private Go-only diagnostic hook. It is not
// serialized into requests, recipes, captures or receipts and grants no authority.
// Tests can observe the existing checkpoints without changing their decisions.
type projectProcessObservationKey struct{}

func observeProjectProcess(ctx context.Context, phase string, pid int) {
	if observe, ok := ctx.Value(projectProcessObservationKey{}).(func(string, int)); ok && observe != nil {
		observe(phase, pid)
	}
}

// This is the sole project subprocess constructor. Each literal executable is
// selected by a private closed recipe, with no shell and no generic fallback.
// A process group includes Go's compiled test/compile children. Cancellation
// kills the group, Wait joins the command and pipe copiers, and final cleanup
// kills lingering group members even after an otherwise successful parent exit.
func runProjectProcess(ctx context.Context, directory string, recipe projectCommand, environment []string, expected value.Map, stdout, stderr io.Writer) (result projectProcessResult, err error) {
	observeProjectProcess(ctx, "entered", 0)
	result = projectProcessResult{Exit: -1}
	defer func() {
		result.Deadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
		result.Canceled = errors.Is(ctx.Err(), context.Canceled)
	}()
	_, args, err := recipe.arguments()
	result.Arguments = args
	if err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	if gate, ok := servicepolicy.Bound(ctx); ok {
		return isolatedProcess(ctx, gate, directory, recipe, expected, stdout, stderr)
	}
	if recipe.client != nil || expected["runner"] == runnerVersion {
		return result, errors.New("missing service validation authority")
	}
	if strings.HasPrefix(recipe.recipe, "cargo-") {
		if err = checkCargoOverrides(directory, environment); err != nil {
			return result, err
		}
	}
	if err = projectTextInputs(directory, environment); err != nil {
		return result, err
	}
	observeProjectProcess(ctx, "inputs-checked", 0)
	command, err := projectProcessCommand(ctx, recipe)
	if err != nil {
		return result, err
	}
	identity, err := projectToolIdentity(ctx, command.Path)
	if err != nil {
		return result, err
	}
	observeProjectProcess(ctx, "tool-identified", 0)
	result.Tool = identity
	if expected != nil && !value.Equal(expected, identity) {
		return result, errors.New("project tool identity changed; needs-refresh")
	}
	command.Path = value.String(identity["path"])
	command.Dir, command.Env = directory, append([]string{}, environment...)
	command.Stdout, command.Stderr = stdout, stderr
	command.WaitDelay = 500 * time.Millisecond
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if err = command.Start(); err != nil {
		return result, err
	}
	result.Started = true
	observeProjectProcess(ctx, "started", command.Process.Pid)
	err = command.Wait()
	result.Joined = true
	observeProjectProcess(ctx, "joined", command.Process.Pid)
	cleanup := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	if cleanup != nil && !errors.Is(cleanup, syscall.ESRCH) {
		err = errors.Join(err, fmt.Errorf("project child cleanup: %w", cleanup))
	}
	observeProjectProcess(ctx, "cleaned", command.Process.Pid)
	if command.ProcessState != nil {
		result.Exit = command.ProcessState.ExitCode()
	}
	result.Deadline = errors.Is(ctx.Err(), context.DeadlineExceeded)
	result.Canceled = errors.Is(ctx.Err(), context.Canceled)
	return result, errors.Join(err, ctx.Err())
}

func checkCargoOverrides(directory string, environment []string) error {
	paths := []string{}
	for depth := 0; ; depth++ {
		if depth >= 256 {
			return errors.New("Cargo configuration ancestry exceeds admission bound")
		}
		paths = append(paths, filepath.Join(directory, ".cargo", "config"), filepath.Join(directory, ".cargo", "config.toml"))
		parent := filepath.Dir(directory)
		if parent == directory {
			break
		}
		directory = parent
	}
	for _, entry := range environment {
		if home, ok := strings.CutPrefix(entry, "HOME="); ok {
			paths = append(paths, filepath.Join(home, ".cargo", "config"), filepath.Join(home, ".cargo", "config.toml"))
		}
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("Cargo tool overrides are unsupported by the controlled adapter")
		}
	}
	return nil
}

// Lookup uses the same literal constructor without starting a process. Pinning
// the resulting native file before admission also detects PATH/tool movement.
func projectCommandIdentity(ctx context.Context, recipe projectCommand) (value.Map, error) {
	if gate, ok := servicepolicy.Bound(ctx); ok {
		return isolatedTool(gate, recipe)
	}
	command, err := projectProcessCommand(ctx, recipe)
	if err != nil {
		return nil, err
	}
	return projectToolIdentity(ctx, command.Path)
}

func projectProcessCommand(ctx context.Context, recipe projectCommand) (*exec.Cmd, error) {
	if recipe.client != nil {
		return nil, errors.New("client operations require service isolation")
	}
	name, args, err := recipe.arguments()
	if err != nil {
		return nil, err
	}
	size := 0
	for _, arg := range args {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return nil, errors.New("project arguments must be valid UTF-8 without NUL")
		}
		size += len(arg)
		if size > 64<<10 {
			return nil, errors.New("project arguments exceed execution bound")
		}
	}
	var command *exec.Cmd
	switch name {
	case "go":
		command = exec.CommandContext(ctx, "go", args...)
	case "gofmt":
		command = exec.CommandContext(ctx, "gofmt", args...)
	case "cargo":
		command = exec.CommandContext(ctx, "cargo", args...)
	default:
		return nil, errors.New("unsupported project tool")
	}
	if command.Err != nil {
		return nil, command.Err
	}
	return command, nil
}

// Controller identities use the existing UTF-8 source-name contract. Reject
// unsupported byte strings before canonical hashing or native dispatch.
func projectTextInputs(directory string, environment []string) error {
	if !utf8.ValidString(directory) || strings.ContainsRune(directory, 0) {
		return errors.New("project directory must be valid UTF-8 without NUL")
	}
	for _, entry := range environment {
		if !utf8.ValidString(entry) || strings.ContainsRune(entry, 0) {
			return errors.New("project environment must be valid UTF-8 without NUL")
		}
	}
	return nil
}
