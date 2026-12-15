package workflow

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The tree digest includes names, bytes, file modes and links of the actual checkout,
// including ignored/untracked inputs. Administrative Git data is excluded. It
// records an execution snapshot, not a grant to read these files through tools.
// Directory records retain the legacy kind-only shape; sourceEffectTree adds
// directory permissions and special bits only for exact callback effect proof.
func projectInputTree(ctx context.Context, directory string) (tasks.SelectedSources, error) {
	if !utf8.ValidString(directory) {
		return tasks.SelectedSources{}, errors.New("project directory must be valid UTF-8")
	}
	tree := tasks.SelectedSources{Resources: value.Map{}, Routes: value.Map{}, Files: []string{}, Missing: []string{}}
	remaining, bytesRemaining := 100000, 128<<20
	var visit func(string, int) error
	visit = func(relative string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth >= 256 || remaining <= 0 {
			return errors.New("project input tree exceeds traversal bound")
		}
		if !utf8.ValidString(relative) {
			return errors.New("project input tree names must be valid UTF-8")
		}
		remaining--
		path := filepath.Join(directory, filepath.FromSlash(relative))
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if !utf8.ValidString(target) {
				return errors.New("project input tree links must be valid UTF-8")
			}
			tree.Resources[relative] = value.Map{"kind": "symlink", "target": target}
		case info.IsDir():
			if relative != "" {
				tree.Resources[relative] = value.Map{"kind": "directory"}
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			entries, readErr := file.ReadDir(remaining + 1)
			closeErr := file.Close()
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return readErr
			}
			if closeErr != nil {
				return closeErr
			}
			if len(entries) > remaining {
				return errors.New("project input tree exceeds traversal bound")
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, entry := range entries {
				if entry.Name() != ".git" {
					if err := visit(filepath.ToSlash(filepath.Join(relative, entry.Name())), depth+1); err != nil {
						return err
					}
				}
			}
		case info.Mode().IsRegular():
			data, mode, err := storage.ReadRegular(path, 8<<20)
			if err != nil {
				return err
			}
			bytesRemaining -= len(data)
			if bytesRemaining < 0 {
				return errors.New("project input tree exceeds byte bound")
			}
			tree.Resources[relative] = value.Map{"kind": "file", "sha256": value.Hash(data), "mode": uint32(mode)}
			tree.Routes[relative] = relative
			tree.Files = append(tree.Files, relative)
		default:
			return errors.New("project input tree contains unsupported special files")
		}
		return nil
	}
	err := visit("", 0)
	return tree, err
}

func (b *ValidationBroker) executionStore() (*tasks.Store, error) {
	repository := b.Repository
	if repository == "" || strings.HasPrefix(repository, "path:") {
		physical, err := filepath.EvalSymlinks(b.Directory)
		if err != nil {
			return nil, err
		}
		repository = "local.invalid/workspace/" + value.Hash([]byte(physical))
	}
	if b.PR != "" {
		return tasks.New(b.Config.Locations, repository, b.PR, b.Directory)
	}
	return tasks.NewRepository(b.Config.Locations, repository, b.Directory)
}

func (b *ValidationBroker) executeProject(ctx context.Context, request Request, op ValidationOperation, source validationEvidence) (value.Map, error) {
	if op.command == nil {
		return op.Execute(ctx)
	}
	// The broker just captured this descriptor identity in current consumed
	// sources. Reuse that same-call observation for the intent; the actual
	// process launch and post-execution checks independently read current bytes.
	tool := source.Tool
	if !value.Equal(tool, op.tool) {
		return nil, errors.New("project tool changed; execution permission needs-refresh")
	}
	tree, err := projectInputTree(ctx, b.Directory)
	if err != nil {
		return nil, err
	}
	store, err := b.executionStore()
	if err != nil {
		return nil, err
	}
	name, arguments, err := op.command.arguments()
	if err != nil {
		return nil, err
	}
	intent := value.Map{"version": 1, "recipe": validationRecipe(op), "command": name, "arguments": arguments, "selected_tests": op.Tests, "necessary_compilation": op.Kind == TargetedTest, "tool": tool, "environment_identity": value.MustDigest(op.environment), "input_tree": value.MustDigest(tree), "consumed_sources": value.MustDigest(source), "profile": value.MustDigest(request.ValidationProfile), "scope": "execution-only"}
	intent["directory"] = b.Directory
	if request.development != nil {
		intent["development_authority"] = value.MustDigest(request.development.payload())
	}
	id, err := store.BeginProjectExecution(ctx, request.ID, op.ID, intent)
	if err != nil {
		return nil, err
	}
	result, executeErr := op.Execute(ctx)
	if result == nil {
		result = value.Map{"command": name, "arguments": arguments, "exit_status": -1, "process_started": false, "process_joined": false, "canceled": errors.Is(ctx.Err(), context.Canceled), "deadline_exceeded": errors.Is(ctx.Err(), context.DeadlineExceeded), "output": "", "stderr": "", "output_truncated": false, "stderr_truncated": false}
	}
	result["necessary_compilation"] = op.Kind == TargetedTest
	result["selected_tests"] = op.Tests
	result["execution_id"] = id
	result["input_tree"] = intent["input_tree"]
	result["consumed_sources"] = intent["consumed_sources"]
	result["environment_identity"] = intent["environment_identity"]
	result["tool"] = tool
	result["scope"] = "execution-only"
	result["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if executeErr != nil {
		result["execution_error"] = executeErr.Error()
	}
	// Terminal accounting must outlive workflow cancellation. Waiting for a
	// private-state lock is bounded and cannot retain a process or pipe copier.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	fresh, sourceErr := validationSources(finishCtx, b.Directory, op)
	if sourceErr != nil || !value.Equal(source, fresh) {
		result["inputs_current"] = false
		executeErr = errors.Join(executeErr, sourceErr, errors.New("consumed project inputs changed during execution; receipt retained, needs-refresh"))
	} else {
		result["inputs_current"] = true
	}
	freshTool, toolErr := fresh.Tool, error(nil)
	if sourceErr != nil {
		freshTool, toolErr = projectCommandIdentity(finishCtx, *op.command)
	}
	if toolErr != nil || !value.Equal(tool, freshTool) {
		result["tool_current"] = false
		executeErr = errors.Join(executeErr, toolErr, errors.New("project tool changed during execution; receipt retained, needs-refresh"))
	} else {
		result["tool_current"] = true
	}
	ref, finishErr := store.FinishProjectExecution(finishCtx, request.ID, op.ID, id, result)
	if finishErr == nil {
		result["execution_receipt"] = ref
	}
	return result, errors.Join(executeErr, finishErr)
}

// Only manifest-established adapter names are registered. All project commands
// have controller-owned classification; arbitrary command recipes are not data.
func projectOperationKind(id string) (ValidationKind, bool) {
	switch id {
	case "go-build", "cargo-build":
		return BroadBuild, true
	case "go-suite", "cargo-suite":
		return BroadSuite, true
	case "go-format":
		return BroadFormatter, true
	case "go-lint":
		return BroadLinter, true
	default:
		return "", false
	}
}

// Cheap name discovery avoids tool hashing/tree traversal for denied broad work.
func projectRecipeIDs(directory string) ([]string, error) {
	ids := []string{}
	for _, manifest := range []struct {
		name string
		ids  []string
	}{{"go.mod", []string{"go-build", "go-suite", "go-format", "go-lint"}}, {"Cargo.toml", []string{"cargo-build", "cargo-suite"}}} {
		if _, err := os.Lstat(filepath.Join(directory, manifest.name)); err == nil {
			ids = append(ids, manifest.ids...)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return ids, nil
}

func projectOperations(ctx context.Context, directory string, locations storage.Locations, selected ...string) ([]ValidationOperation, error) {
	tree, err := projectInputTree(ctx, directory)
	if err != nil {
		return nil, err
	}
	files := append([]string{}, tree.Files...)
	if len(files) == 0 {
		return nil, nil
	}
	for _, resource := range tree.Resources {
		if value.Obj(resource)["kind"] == "symlink" {
			return nil, errors.New("broad project adapters require regular source trees without symlinks")
		}
	}
	goProject, cargoProject := false, false
	for _, name := range files {
		goProject = goProject || name == "go.mod"
		cargoProject = cargoProject || name == "Cargo.toml"
	}
	definitions := []struct {
		id   string
		kind ValidationKind
	}{}
	if goProject {
		definitions = append(definitions, struct {
			id   string
			kind ValidationKind
		}{"go-build", BroadBuild}, struct {
			id   string
			kind ValidationKind
		}{"go-suite", BroadSuite}, struct {
			id   string
			kind ValidationKind
		}{"go-format", BroadFormatter}, struct {
			id   string
			kind ValidationKind
		}{"go-lint", BroadLinter})
	}
	if cargoProject {
		definitions = append(definitions, struct {
			id   string
			kind ValidationKind
		}{"cargo-build", BroadBuild}, struct {
			id   string
			kind ValidationKind
		}{"cargo-suite", BroadSuite})
	}
	operations := []ValidationOperation{}
	tools := map[string]value.Map{}
	for _, definition := range definitions {
		if len(selected) > 0 {
			found := false
			for _, id := range selected {
				found = found || id == definition.id
			}
			if !found {
				continue
			}
		}
		command := &projectCommand{recipe: definition.id}
		if definition.id == "go-format" {
			for _, path := range files {
				if strings.HasSuffix(path, ".go") {
					command.files = append(command.files, path)
				}
			}
		}
		environment := goValidationEnvironment()
		if strings.HasPrefix(definition.id, "cargo-") {
			// No ambient RUSTC/RUSTC_WRAPPER or Cargo aliases are forwarded.
			// Project/user tool overrides require a future verified adapter.
			if err := checkCargoOverrides(directory, environment); err != nil {
				continue
			}
			state, err := locations.Path("tasks")
			if err != nil {
				return nil, err
			}
			environment = append(environment, "CARGO_NET_OFFLINE=true", "RUSTUP_AUTO_INSTALL=0", "RUSTUP_SKIP_UPDATE_CHECK=1", "CARGO_TARGET_DIR="+filepath.Join(state, "project-cache", value.Hash([]byte(directory))))
		}
		if err := projectTextInputs(directory, environment); err != nil {
			return nil, err
		}
		name, _, err := command.arguments()
		if err != nil {
			continue
		}
		tool := tools[name]
		if tool == nil {
			tool, err = projectCommandIdentity(ctx, *command)
			if err == nil {
				tools[name] = tool
			}
		}
		if err != nil {
			// An unavailable ecosystem must not withhold another project's tools.
			continue
		}
		operation := ValidationOperation{ID: definition.id, Revision: "project-native-v1", Kind: definition.kind, Effect: ValidationReadOnly, Paths: files, command: command, environment: environment, tool: tool, project: true}
		operation.Execute = func(parent context.Context) (value.Map, error) {
			ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
			defer cancel()
			stdout, stderr := &metadataOutput{limit: 64 << 10}, &metadataOutput{limit: 64 << 10}
			process, err := runProjectProcess(ctx, directory, *command, environment, tool, stdout, stderr)
			result := value.Map{"command": value.String(tool["path"]), "arguments": process.Arguments, "exit_status": process.Exit, "output": stdout.String(), "output_truncated": stdout.truncated, "stderr": stderr.String(), "stderr_truncated": stderr.truncated, "process_started": process.Started, "process_joined": process.Joined, "deadline_exceeded": process.Deadline, "canceled": process.Canceled, "route": "local"}
			err = errors.Join(err, tasks.RetainProjectOutput(result, "output", stdout.Bytes()), tasks.RetainProjectOutput(result, "stderr", stderr.Bytes()))
			result["stdout_bytes"], result["stderr_bytes"] = stdout.total, stderr.total
			result["stdout_sha256"], result["stderr_sha256"] = stdout.Digest(), stderr.Digest()
			if command.recipe == "go-format" && stdout.Len() > 0 {
				err = errors.Join(err, errors.New("formatter found unformatted project sources"))
			}
			return result, err
		}
		operations = append(operations, operation)
	}
	return operations, nil
}
