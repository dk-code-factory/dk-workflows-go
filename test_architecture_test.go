package workflows

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Guard the suite's execution contract: every independent test participates in
// Go's parallel scheduler, and provider/GitHub adapters are replaced at their
// boundary. Child-process fixture branches may change their own environment.
func TestUnitAndComponentTestArchitecture(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == "upstream" || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			name := filepath.Base(importPath)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = importPath
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
				continue
			}
			parallel := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				// A child's t.Parallel does not make its parent parallel.
				if _, ok := node.(*ast.FuncLit); ok {
					return false
				}
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Parallel" {
					if receiver, ok := selector.X.(*ast.Ident); ok && receiver.Name == "t" {
						parallel = true
					}
				}
				if helper, ok := call.Fun.(*ast.Ident); ok && helper.Name == "runParallelComponentProcess" {
					parallel = true
				}
				return true
			})
			if !parallel {
				t.Errorf("%s: %s must run in parallel or isolate its process-wide settings", path, fn.Name.Name)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			selector, ok := literal.Type.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			alias, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			if imports[alias.Name] == "github.com/dkropachev/universal-ai-sdk" && selector.Sel.Name == "SDKRuntime" || imports[alias.Name] == "github.com/dk-code-factory/dk-workflows-go/internal/github" && selector.Sel.Name == "CLI" {
				t.Errorf("%s: tests must supply an offline component adapter instead of %s", fset.Position(literal.Pos()), selector.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
