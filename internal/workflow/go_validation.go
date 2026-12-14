package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// GoTestOperationID names an exact accepted selection, not an executable command.
func GoTestOperationID(test config.GoTestSelection) string {
	return "go-test:" + test.Path + ":" + test.Name
}

func regularGoInput(root, name string) ([]byte, error) {
	path := filepath.Join(root, filepath.FromSlash(name))
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if physical != path {
		return nil, errors.New("Go validation inputs cannot traverse symlinks")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil, errors.New("Go validation requires bounded regular source files")
	}
	return os.ReadFile(path)
}

// goTestInputs verifies the selected function and scopes compilation to its
// package, local imported packages and module files. Go's own compiler remains
// authoritative for build constraints and compile errors.
func goTestInputs(directory string, test config.GoTestSelection) ([]string, error) {
	if err := test.Validate(); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	mod, err := regularGoInput(root, "go.mod")
	if err != nil {
		return nil, errors.New("targeted Go validation requires a module-root checkout with go.mod")
	}
	module := ""
	for _, line := range strings.Split(string(mod), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "replace" {
			return nil, errors.New("local module replacements require generalized validation environment support")
		}
		if fields[0] == "module" && len(fields) == 2 {
			module = strings.Trim(fields[1], `"`)
		}
	}
	if module == "" {
		return nil, errors.New("cannot establish Go module identity")
	}
	data, err := regularGoInput(root, test.Path)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), test.Path, data, 0)
	if err != nil {
		return nil, err
	}
	testingAlias := ""
	for _, item := range parsed.Imports {
		name, _ := strconv.Unquote(item.Path.Value)
		if name == "testing" {
			testingAlias = "testing"
			if item.Name != nil {
				testingAlias = item.Name.Name
			}
		}
	}
	recognized := false
	for _, decl := range parsed.Decls {
		f, ok := decl.(*ast.FuncDecl)
		if !ok || f.Name.Name != test.Name || f.Recv != nil || f.Type.TypeParams != nil || f.Type.Results != nil || f.Type.Params == nil || len(f.Type.Params.List) != 1 {
			continue
		}
		param := f.Type.Params.List[0]
		if len(param.Names) > 1 {
			continue
		}
		pointer, ok := param.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := pointer.X.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		id, ok := sel.X.(*ast.Ident)
		recognized = ok && id.Name == testingAlias && testingAlias != "" && sel.Sel.Name == "T"
	}
	if !recognized {
		return nil, errors.New("selected Go test is not a recognized func TestName(*testing.T)")
	}
	paths := map[string]bool{"go.mod": true}
	if _, err := os.Lstat(filepath.Join(root, "go.sum")); err == nil {
		if _, err = regularGoInput(root, "go.sum"); err != nil {
			return nil, err
		}
		paths["go.sum"] = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	visited := map[string]bool{}
	var visit func(string, bool) error
	visit = func(dir string, includeTests bool) error {
		if visited[dir] {
			return nil
		}
		visited[dir] = true
		if len(visited) > 256 {
			return errors.New("Go compilation dependency scope exceeds admission limit")
		}
		if dir != "." {
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
				return errors.New("nested modules require generalized validation environment support")
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || !includeTests && strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			name := filepath.ToSlash(filepath.Join(dir, entry.Name()))
			data, err := regularGoInput(root, name)
			if err != nil {
				return err
			}
			paths[name] = true
			if len(paths) > 4096 {
				return errors.New("Go compilation source scope exceeds admission limit")
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments)
			if err != nil {
				return err
			}
			for _, group := range file.Comments {
				for _, comment := range group.List {
					if strings.HasPrefix(comment.Text, "//go:embed") {
						return errors.New("embedded Go compilation inputs require generalized validation resource support")
					}
				}
			}
			for _, item := range file.Imports {
				dependency, err := strconv.Unquote(item.Path.Value)
				if err != nil {
					return err
				}
				if dependency == module {
					if err = visit(".", false); err != nil {
						return err
					}
				} else if strings.HasPrefix(dependency, module+"/") {
					relative := strings.TrimPrefix(dependency, module+"/")
					if filepath.ToSlash(filepath.Clean(relative)) != relative || strings.HasPrefix(relative, "../") {
						return errors.New("unsupported local Go import")
					}
					if err = visit(relative, false); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	dir := filepath.ToSlash(filepath.Dir(test.Path))
	if err = visit(dir, true); err != nil {
		return nil, err
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}

func GoTestOperations(directory string, selected []config.GoTestSelection) ([]ValidationOperation, error) {
	result := []ValidationOperation{}
	for _, test := range selected {
		paths, err := goTestInputs(directory, test)
		if err != nil {
			return nil, err
		}
		selection := test
		result = append(result, ValidationOperation{ID: GoTestOperationID(test), Revision: "go-exact-test-v1", Kind: TargetedTest, Effect: ValidationTestEffect, Tests: []SelectedTest{{Path: test.Path, Name: test.Name}}, Paths: paths, Execute: func(ctx context.Context) (value.Map, error) {
			// Reparse current AST/import scope immediately before the native dispatch.
			fresh, err := goTestInputs(directory, selection)
			if err != nil {
				return nil, err
			}
			if !value.Equal(fresh, paths) {
				return nil, errors.New("Go test compilation scope changed; needs-refresh")
			}
			return executeGoTest(ctx, directory, selection)
		}})
	}
	return result, nil
}

// testOutput retains bounded output while observing run/pass/fail JSON events
// throughout the stream, including after the retained output is truncated.
type testOutput struct {
	mu                       sync.Mutex
	bytes, line              []byte
	dropping, truncated, ran bool
	terminal, name           string
}

func (w *testOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	remaining := 64*1024 - len(w.bytes)
	if remaining > len(p) {
		remaining = len(p)
	}
	w.bytes = append(w.bytes, p[:remaining]...)
	w.truncated = w.truncated || remaining < len(p)
	for _, c := range p {
		if c == '\n' {
			if !w.dropping {
				var event struct{ Action, Test string }
				if json.Unmarshal(w.line, &event) == nil && event.Test == w.name {
					if event.Action == "run" {
						w.ran = true
					}
					if event.Action == "pass" || event.Action == "fail" || event.Action == "skip" {
						w.terminal = event.Action
					}
				}
			}
			w.line = w.line[:0]
			w.dropping = false
		} else if len(w.line) < 64*1024 && !w.dropping {
			w.line = append(w.line, c)
		} else {
			w.dropping = true
		}
	}
	return n, nil
}

// executeGoTest is the sole project executable exception. No executable,
// command arguments, selector regex or environment can be supplied by a model.
func executeGoTest(parent context.Context, directory string, test config.GoTestSelection) (value.Map, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	packagePath := "./" + filepath.ToSlash(filepath.Dir(test.Path))
	if packagePath == "./." {
		packagePath = "."
	}
	args := []string{"test", "-json", "-count=1", "-vet=off", "-mod=readonly", "-p=1", "-timeout=90s", "-run", "^" + test.Name + "$", packagePath}
	command := exec.CommandContext(ctx, "go", args...)
	command.Dir = directory
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TMPDIR", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(key); ok {
			command.Env = append(command.Env, key+"="+v)
		}
	}
	command.Env = append(command.Env, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	command.WaitDelay = 2 * time.Second
	output := &testOutput{name: test.Name}
	command.Stdout = output
	command.Stderr = output
	err := command.Run()
	exit := -1
	if command.ProcessState != nil {
		exit = command.ProcessState.ExitCode()
	}
	result := value.Map{"command": "go", "arguments": args, "selected_test": test, "exit_status": exit, "output": string(output.bytes), "output_truncated": output.truncated, "selected_test_ran": output.ran, "selected_test_result": output.terminal, "necessary_compilation": true, "route": "local"}
	if ctx.Err() != nil {
		result["interrupted"] = true
		return result, ctx.Err()
	}
	if err != nil {
		return result, fmt.Errorf("selected Go test failed: %w", err)
	}
	if !output.ran || output.terminal != "pass" {
		return result, errors.New("selected Go test did not run and pass")
	}
	return result, nil
}

func (r *Runtime) validationBroker(request Request) (*ValidationBroker, error) {
	if r.Validation == nil {
		return nil, errors.New("validation broker unavailable")
	}
	b := *r.Validation
	if b.GoTests {
		if err := request.ValidationProfile.Validate(); err != nil {
			return nil, err
		}
		ops, err := GoTestOperations(r.Directory, request.ValidationProfile.TargetedTests)
		if err != nil {
			return nil, err
		}
		b.Operations = append(append([]ValidationOperation{}, b.Operations...), ops...)
	}
	return &b, nil
}
func (r *Runtime) runValidation(ctx context.Context, request Request) (Outcome, error) {
	out := Outcome{ID: request.ID}
	if err := request.ValidationProfile.Validate(); err != nil {
		return out, err
	}
	request.Role = "validation-controller"
	if len(request.Inputs) != 1 || !value.Text(request.Inputs["operation"]) {
		return out, errors.New("validation controller requires only inputs.operation with one registered selection")
	}
	if len(request.ValidationProfile.TargetedTests) == 0 {
		return out, errors.New("validation controller requires nonempty accepted targeted_tests")
	}
	if r.PR != "" {
		var err error
		request, err = r.RefreshStageContext(ctx, request)
		if err != nil {
			return out, err
		}
	}
	tools, err := r.RepositoryTools(false, request)
	if err != nil {
		return out, err
	}
	for _, tool := range tools {
		if tool.Name != "run_validation" {
			continue
		}
		raw, _ := json.Marshal(value.Map{"operation": request.Inputs["operation"]})
		result, err := tool.Execute(ctx, raw)
		out.Report = value.Map{"complete": err == nil, "validation": result}
		out.Complete = err == nil
		return out, err
	}
	return out, errors.New("selected validation operation unavailable")
}
func (r *Runtime) captureValidation(ctx context.Context, request Request) (tasks.Capture, error) {
	if r.PR != "" {
		if _, err := r.RefreshStageContext(ctx, request); err != nil {
			return tasks.Capture{}, err
		}
	}
	b, err := r.validationBroker(request)
	if err != nil {
		return tasks.Capture{}, err
	}
	if err = b.checkProfile(request, false); err != nil {
		return tasks.Capture{}, err
	}
	for _, op := range b.Operations {
		if op.ID == value.String(request.Inputs["operation"]) {
			if err := validateOperation(op, request); err != nil {
				return tasks.Capture{}, err
			}
			source, err := tasks.CaptureSelectedSources(ctx, b.Directory, op.Paths, nil)
			if err != nil {
				return tasks.Capture{}, err
			}
			return tasks.Capture{Cacheable: true, Fingerprint: value.MustDigest(value.Map{"source": source, "recipe": validationRecipe(op), "selection": request.ValidationProfile.TargetedTests})}, nil
		}
	}
	return tasks.Capture{}, errors.New("unrecognized selected validation operation")
}
