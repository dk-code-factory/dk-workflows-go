package workflows

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestTestsRunInParallel(t *testing.T) {
	t.Parallel()
	walkTestFiles(t, func(fset *token.FileSet, path string, file *ast.File) {
		parallelTestViolations(fset, path, file, t.Errorf)
	})
}

func parallelTestViolations(fset *token.FileSet, path string, file *ast.File, report func(string, ...any)) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
			continue
		}
		if suffix := strings.TrimPrefix(fn.Name.Name, "Test"); suffix != "" {
			r, _ := utf8.DecodeRuneInString(suffix)
			if unicode.IsLower(r) {
				continue
			}
		}
		// TestMain, benchmarks, fuzz targets and Test-prefixed helpers with a
		// different signature are not ordinary Go tests.
		if fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 0 {
			continue
		}
		field := fn.Type.Params.List[0]
		pointer, ok := field.Type.(*ast.StarExpr)
		if !ok || !testImportedSelector(file, pointer.X, "testing", "T") {
			continue
		}
		if len(field.Names) == 1 && field.Names[0].Name != "_" && testBodyRunsParallel(path, file, fn.Body, field.Names[0]) {
			continue
		}
		report("%s: %s: make sure tests are running in parallel. Add t.Parallel() on this test's *testing.T parameter, or use the isolated component-process pattern", fset.Position(fn.Pos()), fn.Name.Name)
	}
}

func testBodyRunsParallel(path string, file *ast.File, body *ast.BlockStmt, parameter *ast.Ident) bool {
	for _, stmt := range body.List {
		switch stmt := stmt.(type) {
		case *ast.ExprStmt:
			if testParallelCall(stmt.X, parameter) {
				return true
			}
		case *ast.IfStmt:
			if stmt.Init != nil || stmt.Else != nil {
				continue
			}
			// Only the parent schedules these tests in parallel. The child
			// must remain serial so that it can use t.Setenv.
			if condition, ok := stmt.Cond.(*ast.UnaryExpr); ok && condition.Op == token.NOT {
				if call, ok := condition.X.(*ast.CallExpr); ok && len(call.Args) == 0 && testImportedSelector(file, call.Fun, "github.com/dk-code-factory/dk-workflows-go/internal/testprocess", "IsChild") {
					if testBodyRunsParallel(path, file, stmt.Body, parameter) {
						return true
					}
				}
			}
			// This existing workflow helper owns the same parent/child gate.
			// Require its actual call/argument and the parent's early return.
			if filepath.ToSlash(filepath.Dir(path)) == "internal/workflow" {
				call, ok := stmt.Cond.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 || !testParameterReference(call.Args[0], parameter) {
					continue
				}
				helper, ok := call.Fun.(*ast.Ident)
				if ok && helper.Name == "runParallelComponentProcess" && helper.Obj == nil && len(stmt.Body.List) == 1 {
					if ret, ok := stmt.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 0 {
						return true
					}
				}
			}
		case *ast.ReturnStmt, *ast.BranchStmt:
			return false
		}
	}
	return false
}

func testParallelCall(expr ast.Expr, parameter *ast.Ident) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Parallel" && testParameterReference(selector.X, parameter)
}

func testParameterReference(expr ast.Expr, parameter *ast.Ident) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj != nil && id.Obj == parameter.Obj
}

func testImportedSelector(file *ast.File, expr ast.Expr, importPath, name string) bool {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != importPath {
			continue
		}
		alias := filepath.Base(path)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if alias == "." {
			id, ok := expr.(*ast.Ident)
			return ok && id.Name == name && id.Obj == nil
		}
		selector, ok := expr.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != name {
			return false
		}
		id, ok := selector.X.(*ast.Ident)
		return ok && id.Name == alias && id.Obj == nil
	}
	return false
}

func TestParallelTestChecker(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, source string
		violations   int
	}{
		{"parallel", `func TestExample(t *testing.T) { t.Parallel() }`, 0},
		{"renamed parameter", `func TestExample(check *testing.T) { check.Parallel() }`, 0},
		{"serial", `func TestExample(t *testing.T) { t.Log("serial") }`, 1},
		{"unnamed parameter", `func TestExample(*testing.T) {}`, 1},
		{"blank parameter", `func TestExample(_ *testing.T) {}`, 1},
		{"child only", `func TestExample(t *testing.T) { t.Run("child", func(t *testing.T) { t.Parallel() }) }`, 1},
		{"parent and child", `func TestExample(t *testing.T) { t.Parallel(); t.Run("child", func(t *testing.T) { t.Parallel() }) }`, 0},
		{"unused closure", `func TestExample(t *testing.T) { _ = func() { t.Parallel() } }`, 1},
		{"conditional", `func TestExample(t *testing.T) { if false { t.Parallel() } }`, 1},
		{"loop", `func TestExample(t *testing.T) { for false { t.Parallel() } }`, 1},
		{"deferred", `func TestExample(t *testing.T) { defer t.Parallel() }`, 1},
		{"goroutine", `func TestExample(t *testing.T) { go t.Parallel() }`, 1},
		{"method value", `func TestExample(t *testing.T) { _ = t.Parallel }`, 1},
		{"comment and string", `func TestExample(t *testing.T) { /* t.Parallel() */ t.Log("t.Parallel()") }`, 1},
		{"wrong receiver", `func TestExample(check *testing.T) { t := new(testing.T); t.Parallel() }`, 1},
		{"shadowed parameter", `func TestExample(t *testing.T) { if t := new(testing.T); true { t.Parallel() } }`, 1},
		{"unreachable", `func TestExample(t *testing.T) { return; t.Parallel() }`, 1},
		{"isolated parent", `func TestExample(t *testing.T) { if !testprocess.IsChild() { t.Parallel() }; if runInTestProcess(t) { return } }`, 0},
		{"child only gate", `func TestExample(t *testing.T) { if testprocess.IsChild() { t.Parallel() } }`, 1},
		{"empty parent gate", `func TestExample(t *testing.T) { if !testprocess.IsChild() {} }`, 1},
		{"helper", `func TestExample(t *testing.T) { if runParallelComponentProcess(t) { return } }`, 0},
		{"wrong helper argument", `func TestExample(t *testing.T) { if runParallelComponentProcess(new(testing.T)) { return } }`, 1},
		{"unused helper", `func TestExample(t *testing.T) { _ = runParallelComponentProcess }`, 1},
		{"nested helper", `func TestExample(t *testing.T) { if false { if runParallelComponentProcess(t) { return } } }`, 1},
		{"helper without return", `func TestExample(t *testing.T) { if runParallelComponentProcess(t) {} }`, 1},
		{"local helper shadow", `func TestExample(t *testing.T) { runParallelComponentProcess := func(*testing.T) bool { return false }; if runParallelComponentProcess(t) { return } }`, 1},
		{"local package shadow", `func TestExample(t *testing.T) { testprocess := struct{ IsChild func() bool }{}; if !testprocess.IsChild() { t.Parallel() } }`, 1},
		{"non-tests", `func TestMain(m *testing.M) {}; func Testhelper(t *testing.T) {}; func TestHelper() {}; func BenchmarkExample(b *testing.B) {}; func FuzzExample(f *testing.F) {}; type suite struct{}; func (suite) TestExample(t *testing.T) {}`, 0},
		{"all violations", `func TestOne(t *testing.T) {}; func TestTwo(t *testing.T) {}; func TestThree(t *testing.T) { t.Parallel() }`, 2},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			// The same rules apply with standard, aliased and dot imports.
			for _, alias := range []string{"testing", "check", "."} {
				source := strings.ReplaceAll(fixture.source, "testing.", alias+".")
				if alias == "." {
					source = strings.ReplaceAll(source, "..", "")
				}
				source = fmt.Sprintf("package fixture\nimport (%s \"testing\"; \"github.com/dk-code-factory/dk-workflows-go/internal/testprocess\")\n%s", alias, source)
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, "fixture_test.go", source, 0)
				if err != nil {
					t.Fatal(err)
				}
				var diagnostics []string
				parallelTestViolations(fset, "internal/workflow/fixture_test.go", file, func(format string, args ...any) {
					diagnostics = append(diagnostics, fmt.Sprintf(format, args...))
				})
				if len(diagnostics) != fixture.violations {
					t.Fatalf("import %q: want %d violations, got %v", alias, fixture.violations, diagnostics)
				}
				for _, diagnostic := range diagnostics {
					if !strings.Contains(diagnostic, "fixture_test.go:3:") || !strings.Contains(diagnostic, "make sure tests are running in parallel") || !strings.Contains(diagnostic, "t.Parallel()") {
						t.Fatalf("missing source location, parallel execution instruction or fix: %s", diagnostic)
					}
				}
			}
		})
	}
}
