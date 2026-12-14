package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
)

// This is the sole Go project process boundary. Both argument forms are fixed
// here, scoped to the same accepted package, with an identical environment.
func goValidationCommand(ctx context.Context, directory string, test config.GoTestSelection, metadata bool, stdout, stderr io.Writer) ([]string, int, error) {
	packagePath := "./" + filepath.ToSlash(filepath.Dir(test.Path))
	if packagePath == "./." {
		packagePath = "."
	}
	args := []string{"test", "-json", "-count=1", "-vet=off", "-mod=readonly", "-p=1", "-timeout=90s", "-run", "^" + test.Name + "$", packagePath}
	if metadata {
		args = []string{"list", "-e", "-json", "-deps", "-test", "-mod=readonly", packagePath}
	}
	command := exec.CommandContext(ctx, "go", args...)
	command.Dir = directory
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TMPDIR", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(key); ok {
			command.Env = append(command.Env, key+"="+v)
		}
	}
	command.Env = append(command.Env, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	command.WaitDelay = 2 * time.Second
	command.Stdout, command.Stderr = stdout, stderr
	err := command.Run()
	exit := -1
	if command.ProcessState != nil {
		exit = command.ProcessState.ExitCode()
	}
	return command.Args[1:], exit, err
}

type goPackage struct {
	Incomplete                                                              bool
	Dir, ImportPath, Name, ForTest                                          string
	Standard                                                                bool
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles, SFiles, HFiles, SysoFiles []string
	EmbedPatterns, TestEmbedPatterns, XTestEmbedPatterns                    []string
	Error                                                                   *struct{ Err string }
	DepsErrors                                                              []struct{ Err string }
	Module                                                                  *struct {
		Path, Dir, GoMod string
		Replace          any
	}
}
type metadataOutput struct {
	bytes.Buffer
	truncated bool
}

func (w *metadataOutput) Write(p []byte) (int, error) {
	n := len(p)
	available := (4 << 20) - w.Len()
	if available > len(p) {
		available = len(p)
	}
	_, _ = w.Buffer.Write(p[:available])
	w.truncated = w.truncated || available < len(p)
	return n, nil
}

func readGoPackages(parent context.Context, directory string, test config.GoTestSelection) ([]goPackage, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	output := &metadataOutput{}
	stderr := &metadataOutput{}
	if _, _, err := goValidationCommand(ctx, directory, test, true, output, stderr); err != nil {
		return nil, fmt.Errorf("Go package metadata unavailable: %w: %.1024s", err, stderr.String())
	}
	if output.truncated || stderr.truncated {
		return nil, errors.New("Go package metadata exceeds admission bound")
	}
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	packages := []goPackage{}
	for {
		var p goPackage
		err := decoder.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("malformed Go package metadata: %w", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("Go metadata unavailable for %s: %.1024s", p.ImportPath, p.Error.Err)
		}
		if len(p.DepsErrors) != 0 {
			return nil, fmt.Errorf("Go dependency metadata unavailable for %s: %.1024s", p.ImportPath, p.DepsErrors[0].Err)
		}
		if p.Incomplete {
			return nil, errors.New("Go package metadata is incomplete")
		}

		if p.Dir == "" || p.ImportPath == "" {
			return nil, errors.New("incomplete Go package metadata")
		}
		packages = append(packages, p)
		if len(packages) > 1024 {
			return nil, errors.New("Go dependency metadata exceeds package bound")
		}
	}
	if len(packages) == 0 {
		return nil, errors.New("empty Go package metadata")
	}
	return packages, nil
}

func inspectGoTestInputs(ctx context.Context, directory string, test config.GoTestSelection) ([]string, error) {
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
		return nil, errors.New("targeted Go validation requires a module-root checkout with regular go.mod")
	}
	// Go itself parses module identity (including quoted paths and comments).
	// Unused replacement directives remain unsupported too.
	for _, line := range strings.Split(string(mod), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "replace" {
			return nil, errors.New("module replacements require generalized validation environment support")
		}
	}
	packages, err := readGoPackages(ctx, root, test)
	if err != nil {
		return nil, err
	}
	selectedDir := filepath.Join(root, filepath.Dir(test.Path))
	var selected *goPackage
	for i := range packages {
		p := &packages[i]
		expected := ""
		if p.Module != nil {
			expected = p.Module.Path
			if dir := filepath.ToSlash(filepath.Dir(test.Path)); dir != "." {
				expected += "/" + dir
			}
		}
		if p.Dir == selectedDir && p.ForTest == "" && p.Module != nil && p.ImportPath == expected {
			if selected != nil {
				return nil, errors.New("ambiguous selected Go package metadata")
			}
			selected = p
		}
	}
	if selected == nil || selected.Module.Dir != root || selected.Module.Path == "" || selected.Module.Replace != nil {
		return nil, errors.New("selected Go package is outside the supported root module")
	}
	activeTests := append(append([]string{}, selected.TestGoFiles...), selected.XTestGoFiles...)
	active := false
	for _, name := range activeTests {
		active = active || name == filepath.Base(test.Path)
	}
	if !active {
		return nil, errors.New("selected Go test file is excluded by current native build constraints")
	}
	matches := 0
	recognized := false
	for _, name := range activeTests {
		relative := filepath.ToSlash(filepath.Join(filepath.Dir(test.Path), name))
		data, err := regularGoInput(root, relative)
		if err != nil {
			return nil, err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), relative, data, 0)
		if err != nil {
			return nil, err
		}
		alias := ""
		for _, item := range parsed.Imports {
			path, _ := strconv.Unquote(item.Path.Value)
			if path == "testing" {
				alias = "testing"
				if item.Name != nil {
					alias = item.Name.Name
				}
			}
		}
		for _, decl := range parsed.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Name.Name != test.Name || f.Recv != nil {
				continue
			}
			matches++
			if relative != test.Path || f.Type.TypeParams != nil || f.Type.Results != nil || f.Type.Params == nil || len(f.Type.Params.List) != 1 {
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
			selector, ok := pointer.X.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			id, ok := selector.X.(*ast.Ident)
			recognized = ok && alias != "" && id.Name == alias && selector.Sel.Name == "T"
		}
	}
	if matches != 1 || !recognized {
		return nil, errors.New("selected Go test must uniquely identify one active file/function across internal and external test packages")
	}
	paths := map[string]bool{}
	var addResource func(string, string) error
	visitedIncludes := map[string]bool{}
	includeDirective := regexp.MustCompile(`^\s*#\s*include\b`)
	include := regexp.MustCompile(`^\s*#\s*include\s+"([^"\r\n]+)"\s*(?://.*)?$`)
	addResource = func(name string, includeBase string) error {
		clean := filepath.ToSlash(filepath.Clean(name))
		if clean != name || filepath.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
			return errors.New("Go compilation resource leaves the root module")
		}
		contextKey := name + "\x00" + includeBase
		if visitedIncludes[contextKey] {
			return nil
		}
		visitedIncludes[contextKey] = true
		if len(visitedIncludes) > 8192 {
			return errors.New("Go assembly include contexts exceed admission limit")
		}
		data, err := regularGoInput(root, name)
		if err != nil {
			return nilResource(err, name)
		}
		paths[name] = true
		if len(paths) > 4096 {
			return errors.New("Go compilation resource scope exceeds admission limit")
		}
		if strings.HasSuffix(name, ".s") || strings.HasSuffix(name, ".h") {
			for _, line := range strings.Split(string(data), "\n") {
				if !includeDirective.MatchString(line) {
					continue
				}
				parts := include.FindStringSubmatch(line)
				if len(parts) != 2 {
					return errors.New("opaque assembly include requires generalized validation resource support")
				}
				if filepath.IsAbs(parts[1]) || strings.ContainsAny(parts[1], "\\\x00") {
					return errors.New("unsupported nonlocal assembly include")
				}
				target := filepath.ToSlash(filepath.Clean(filepath.Join(includeBase, parts[1])))
				if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(target))); err == nil {
					if err = addResource(target, includeBase); err != nil {
						return err
					}
				} else if errors.Is(err, os.ErrNotExist) && (parts[1] == "textflag.h" || parts[1] == "funcdata.h" || parts[1] == "go_asm.h") {
					// Recognized Go toolchain/generated headers; full toolchain environment
					// receipts remain separate from local project-resource freshness.
				} else {
					return errors.New("unsupported nonlocal assembly include")
				}
			}
		}
		return nil
	}
	if err = addResource("go.mod", "."); err != nil {
		return nil, err
	}
	if _, err = os.Lstat(filepath.Join(root, "go.sum")); err == nil {
		if err = addResource("go.sum", "."); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, p := range packages {
		if p.Standard {
			continue
		}
		if p.ImportPath == selected.ImportPath+".test" && p.Name == "main" {
			continue
		} // Go-generated test main, derived from captured active tests.
		relative, err := filepath.Rel(root, p.Dir)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, errors.New("nonlocal dependency resources require generalized validation environment support")
		}
		if p.Module != nil && (p.Module.Dir != root || p.Module.Replace != nil) {
			return nil, errors.New("nested or replaced module compilation is unsupported")
		}
		if len(p.EmbedPatterns)+len(p.TestEmbedPatterns)+len(p.XTestEmbedPatterns) > 0 {
			return nil, errors.New("embedded Go inputs require generalized validation resource support")
		}
		names := append(append(append(append(append(append([]string{}, p.GoFiles...), p.TestGoFiles...), p.XTestGoFiles...), p.SFiles...), p.HFiles...), p.SysoFiles...)
		for _, name := range names {
			if filepath.IsAbs(name) {
				return nil, errors.New("opaque generated Go inputs are unsupported")
			}
			if err = addResource(filepath.ToSlash(filepath.Join(relative, name)), filepath.ToSlash(relative)); err != nil {
				return nil, err
			}
		}
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}
func nilResource(err error, name string) error {
	return fmt.Errorf("Go compilation resource %s unavailable: %w", name, err)
}
