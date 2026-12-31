package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/scanner"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// This metadata adapter selects a private recipe for the accepted Go package.
// projectCommand.arguments owns argv; projectProcessCommand constructs native
// commands, and runProjectProcess supervises metadata and validation execution.
func goValidationCommand(ctx context.Context, directory string, test config.GoTestSelection, metadata bool, environment []string, stdout, stderr io.Writer) ([]string, int, error) {
	recipe := projectCommand{recipe: "go-test", test: test}
	if metadata {
		recipe.recipe = "go-metadata"
	}
	result, err := runProjectProcess(ctx, directory, recipe, environment, nil, stdout, stderr)
	return result.Arguments, result.Exit, err
}

func goValidationEnvironment() []string {
	var environment []string
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TMPDIR", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(key); ok {
			environment = append(environment, key+"="+v)
		}
	}
	cache := os.Getenv("GOMODCACHE")
	if cache == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		if home != "" {
			cache = filepath.Join(home, "go", "pkg", "mod")
		}
	}
	if cache != "" {
		if physical, err := filepath.EvalSymlinks(cache); err == nil {
			cache = physical
		}
		environment = append(environment, "GOMODCACHE="+cache)
	}
	environment = append(environment, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	return environment
}

type goModuleResources struct {
	Directory, Path, Version, GoMod, GoModHash string
	Files                                      map[string]string
	MissingGoMod                               bool
}
type goTestEvidence struct {
	Paths       []string
	Modules     []goModuleResources
	Environment []string
	Tool        value.Map
}

func goCacheDirectory(environment []string) (string, error) {
	env := map[string]string{}
	for _, entry := range environment {
		key, v, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = v
		}
	}
	cache := env["GOMODCACHE"]
	if cache == "" {
		home := env["HOME"]
		if home == "" {
			home = env["USERPROFILE"]
		}
		if home == "" {
			return "", errors.New("Go module cache location unavailable")
		}
		cache = filepath.Join(home, "go", "pkg", "mod")
	}
	if !filepath.IsAbs(cache) {
		return "", errors.New("Go module cache must be absolute")
	}
	physical, err := filepath.EvalSymlinks(cache)
	if err != nil || physical != filepath.Clean(cache) {
		return "", errors.New("Go module cache cannot traverse symlinks")
	}
	return physical, nil
}
func escapedGoModule(text string) (string, error) {
	if text == "" || strings.ContainsAny(text, "!\\\x00") || filepath.ToSlash(filepath.Clean(text)) != text || strings.HasPrefix(text, "/") || text == ".." || strings.HasPrefix(text, "../") {
		return "", errors.New("invalid Go module cache identity")
	}
	var b strings.Builder
	for _, c := range text {
		if c >= 'A' && c <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(c + ('a' - 'A'))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String(), nil
}

type goPackage struct {
	Incomplete                                                              bool
	Dir, ImportPath, Name, ForTest                                          string
	Standard                                                                bool
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles, SFiles, HFiles, SysoFiles []string
	EmbedFiles, TestEmbedFiles, XTestEmbedFiles                             []string
	Error                                                                   *struct{ Err string }
	DepsErrors                                                              []struct{ Err string }
	Module                                                                  *struct {
		Path, Version, Dir, GoMod string
		Replace                   any
	}
}
type metadataOutput struct {
	buffer    bytes.Buffer
	truncated bool
	limit     int
	total     int64
	digest    hash.Hash
}

// Do not embed bytes.Buffer: its promoted ReadFrom would let io.Copy in
// os/exec bypass the bounded Write implementation entirely.
func (w *metadataOutput) Len() int       { return w.buffer.Len() }
func (w *metadataOutput) String() string { return w.buffer.String() }
func (w *metadataOutput) Bytes() []byte  { return w.buffer.Bytes() }
func (w *metadataOutput) Digest() string {
	if w.digest == nil {
		return value.Hash(nil)
	}
	return hex.EncodeToString(w.digest.Sum(nil))
}

func (w *metadataOutput) Write(p []byte) (int, error) {
	n := len(p)
	w.total += int64(n)
	if w.digest == nil {
		w.digest = sha256.New()
	}
	_, _ = w.digest.Write(p)
	limit := w.limit
	if limit == 0 {
		limit = 4 << 20
	}
	available := limit - w.Len()
	if available > len(p) {
		available = len(p)
	}
	_, _ = w.buffer.Write(p[:available])
	w.truncated = w.truncated || available < len(p)
	return n, nil
}

func readGoPackages(parent context.Context, directory string, test config.GoTestSelection, environment []string) ([]goPackage, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	output := &metadataOutput{}
	stderr := &metadataOutput{}
	if _, _, err := goValidationCommand(ctx, directory, test, true, environment, output, stderr); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Go package metadata unavailable: %w: %.1024s", err, stderr.String())
	}
	if output.truncated || stderr.truncated {
		return nil, errors.New("Go package metadata exceeds admission bound")
	}
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	packages := []goPackage{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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
		if _, ok := servicepolicy.Bound(ctx); ok && !p.Standard {
			if isGoWorkspace(ctx) && p.Module != nil && strings.HasPrefix(p.Module.Dir, isolatedRoot+"/") {
				module := strings.TrimPrefix(p.Module.Dir, isolatedRoot+"/")
				relative, err := filepath.Rel(p.Module.Dir, p.Dir)
				if err != nil || !filepath.IsLocal(relative) || !goWorkspaceModule(module) {
					return nil, errors.New("invalid workspace module")
				}
				p.Module.Dir = filepath.Join(directory, module)
				p.Dir = filepath.Join(p.Module.Dir, relative)
			} else if p.Module != nil && p.Module.Dir == isolatedRoot {
				relative, err := filepath.Rel(isolatedRoot, p.Dir)
				if err != nil || !filepath.IsLocal(relative) {
					return nil, errors.New("package outside isolated workspace")
				}
				p.Dir = filepath.Join(directory, relative)
				p.Module.Dir = directory
			} else if p.Module != nil && p.Module.Dir == directory {
				return nil, errors.New("invalid isolated module path")
			}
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

// A header shared by several packages counts once as a resource. Its nested
// includes still need to be followed relative to every distinct package base.
type goResourceVisits struct {
	files    map[[2]string]bool
	contexts map[[3]string]bool
}

func (v goResourceVisits) visit(root, name, base string) (bool, error) {
	key := [3]string{root, name, base}
	if v.contexts[key] {
		return false, nil
	}
	v.contexts[key] = true
	if len(v.contexts) > 8192 {
		return false, errors.New("Go assembly include contexts exceed admission limit")
	}
	v.files[[2]string{root, name}] = true
	if len(v.files) > 4096 {
		return false, errors.New("Go compilation resource scope exceeds admission limit")
	}
	return true, nil
}

func inspectGoTestEvidence(ctx context.Context, directory string, test config.GoTestSelection, environment []string) (*goTestEvidence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
	moduleRoot := root
	within := test.Path
	if isGoWorkspace(ctx) {
		if _, err := clientFor(ctx, root); err != nil {
			return nil, err
		}
		module, path, found := strings.Cut(test.Path, "/")
		if !found || !goWorkspaceModule(module) {
			return nil, errors.New("test outside Go workspace modules")
		}
		moduleRoot = filepath.Join(root, module)
		within = path
	}
	mod, err := regularGoInput(moduleRoot, "go.mod")
	if err != nil {
		return nil, errors.New("targeted Go validation requires a module-root checkout with regular go.mod")
	}
	// Go itself parses module identity (including quoted paths and comments).
	// Tokenize directive punctuation independently of whitespace, so even unused
	// replacement blocks are rejected before metadata admission.
	if err := rejectGoReplacements(ctx, mod); err != nil {
		return nil, err
	}
	packages, err := readGoPackages(ctx, root, test, environment)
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
			if dir := filepath.ToSlash(filepath.Dir(within)); dir != "." {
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
	if selected == nil || selected.Module.Dir != moduleRoot || selected.Module.Path == "" || selected.Module.Replace != nil {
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
	if isGoWorkspace(ctx) {
		// All three modules may contribute to compilation. Pin the entire
		// workspace, while admitting only the exact active function above.
		tree, err := projectInputTree(ctx, root)
		if err != nil {
			return nil, err
		}
		tool, err := projectCommandIdentity(ctx, projectCommand{recipe: "go-test", test: test})
		if err != nil {
			return nil, err
		}
		return &goTestEvidence{Paths: tree.Files, Environment: environment, Tool: tool}, nil
	}
	paths := map[string]bool{}
	var addResource func(string, string, string) error
	modules := map[string]*goModuleResources{}
	visits := goResourceVisits{files: map[[2]string]bool{}, contexts: map[[3]string]bool{}}
	includeDirective := regexp.MustCompile(`^\s*#\s*include\b`)
	include := regexp.MustCompile(`^\s*#\s*include\s+"([^"\r\n]+)"\s*(?://.*)?$`)
	addResource = func(resourceRoot, name string, includeBase string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean := filepath.ToSlash(filepath.Clean(name))
		if clean != name || filepath.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
			return errors.New("Go compilation resource leaves the root module")
		}
		if fresh, err := visits.visit(resourceRoot, name, includeBase); err != nil || !fresh {
			return err
		}
		data, err := regularGoInput(resourceRoot, name)
		if err != nil {
			return nilResource(err, name)
		}
		if resourceRoot == root {
			paths[name] = true
		} else {
			modules[resourceRoot].Files[name] = value.Hash(data)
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
				if _, err := os.Lstat(filepath.Join(resourceRoot, filepath.FromSlash(target))); err == nil {
					if err = addResource(resourceRoot, target, includeBase); err != nil {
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
	if err = addResource(root, "go.mod", "."); err != nil {
		return nil, err
	}
	if _, err = os.Lstat(filepath.Join(root, "go.sum")); err == nil {
		if err = addResource(root, "go.sum", "."); err != nil {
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

		resourceRoot := root
		if p.Module == nil || p.Module.Replace != nil {
			return nil, errors.New("missing or replaced dependency module identity")
		}
		if p.Module.Dir != root {
			if gate, ok := servicepolicy.Bound(ctx); ok {
				// The immutable toolchain digest pins the offline proxy. Never
				// interpret paths returned by the container as a host cache.
				policy, err := gate.Current()
				module, mErr := escapedGoModule(p.Module.Path)
				version, vErr := escapedGoModule(p.Module.Version)
				if err != nil || policy.Registry != "proxy.golang.org" || mErr != nil || vErr != nil || strings.Contains(version, "/") || !strings.HasPrefix(version, "v") || p.Module.Dir != "/work/modules/"+module+"@"+version || !strings.HasPrefix(p.Dir+"/", p.Module.Dir+"/") {
					return nil, errors.New("unverified isolated module dependency")
				}
				continue
			}
			cache, err := goCacheDirectory(environment)
			if err != nil {
				return nil, err
			}
			modulePath, err := escapedGoModule(p.Module.Path)
			if err != nil {
				return nil, err
			}
			version, err := escapedGoModule(p.Module.Version)
			if err != nil || strings.Contains(version, "/") || !strings.HasPrefix(version, "v") {
				return nil, errors.New("invalid versioned Go module cache identity")
			}
			expected := filepath.Join(cache, filepath.FromSlash(modulePath)+"@"+version)
			if p.Module.Dir != expected || p.Module.GoMod != filepath.Join(cache, "cache", "download", filepath.FromSlash(modulePath), "@v", version+".mod") {
				return nil, errors.New("dependency module does not match its native cache identity")
			}
			resourceRoot = expected
			if _, ok := modules[resourceRoot]; !ok {
				modules[resourceRoot] = &goModuleResources{Directory: resourceRoot, Path: p.Module.Path, Version: p.Module.Version, GoMod: p.Module.GoMod, Files: map[string]string{}}
				if _, err := os.Lstat(filepath.Join(resourceRoot, "go.mod")); errors.Is(err, os.ErrNotExist) {
					// Go synthesizes the cached declaration for legacy archives.
					// Preserve absence too, so creating an extracted declaration
					// cannot silently keep old delivered admission.
					modules[resourceRoot].MissingGoMod = true
				} else if err != nil {
					return nil, err
				} else if err := addResource(resourceRoot, "go.mod", "."); err != nil {
					return nil, err
				}
				// Go reads the cached module declaration outside the extracted tree too.
				modBytes, err := regularGoInput(cache, filepath.ToSlash(filepath.Join("cache", "download", modulePath, "@v", version+".mod")))
				if err != nil {
					return nil, err
				}
				modules[resourceRoot].GoModHash = value.Hash(modBytes)
			}
		}
		relative, err := filepath.Rel(resourceRoot, p.Dir)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return nil, errors.New("Go package leaves its admitted module")
		}
		names := append(append(append(append([]string{}, p.GoFiles...), p.SFiles...), p.HFiles...), p.SysoFiles...)
		names = append(names, p.EmbedFiles...)
		// Only selected-package tests are compiled, never imported dependency tests.
		if p.Dir == selected.Dir && (p.ForTest == "" || p.ForTest == selected.ImportPath) {
			names = append(names, p.TestGoFiles...)
			names = append(names, p.XTestGoFiles...)
			names = append(names, p.TestEmbedFiles...)
			names = append(names, p.XTestEmbedFiles...)
		}
		for _, name := range names {
			if filepath.IsAbs(name) {
				return nil, errors.New("opaque generated Go inputs are unsupported")
			}
			if err := addResource(resourceRoot, filepath.ToSlash(filepath.Join(relative, name)), filepath.ToSlash(relative)); err != nil {
				return nil, err
			}
		}
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	tool, err := projectCommandIdentity(ctx, projectCommand{recipe: "go-test", test: test})
	if err != nil {
		return nil, err
	}
	evidence := &goTestEvidence{Paths: result, Environment: append([]string{}, environment...), Tool: tool}
	keys := make([]string, 0, len(modules))
	for key := range modules {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		evidence.Modules = append(evidence.Modules, *modules[key])
	}
	return evidence, nil
}
func nilResource(err error, name string) error {
	return fmt.Errorf("Go compilation resource %s unavailable: %w", name, err)
}

// Only top-level directives count; comments, quoted identities and module paths
// inside require/exclude blocks must not be mistaken for replacement directives.
// Input size is already bounded by regularGoInput; no module command is exposed.
func rejectGoReplacements(ctx context.Context, mod []byte) error {
	var lexer scanner.Scanner
	lexer.Init(bytes.NewReader(mod))
	lexer.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanRawStrings | scanner.ScanComments | scanner.SkipComments
	var syntaxErr error
	lexer.Error = func(_ *scanner.Scanner, message string) {
		syntaxErr = errors.New("invalid module declaration: " + message)
	}
	depth, previousLine := 0, 0
	for token := lexer.Scan(); token != scanner.EOF; token = lexer.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth == 0 && lexer.Position.Line != previousLine && token == scanner.Ident && lexer.TokenText() == "replace" {
			return errors.New("module replacements require generalized validation environment support")
		}
		previousLine = lexer.Position.Line
		if token == '(' {
			depth++
		}
		if token == ')' {
			depth--
		}
	}
	return syntaxErr
}
