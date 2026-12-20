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

// Provider/GitHub adapters are replaced at their boundary.
func TestUnitAndComponentTestArchitecture(t *testing.T) {
	t.Parallel()
	walkTestFiles(t, func(fset *token.FileSet, path string, file *ast.File) {
		imports := map[string]string{}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Base(importPath)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = importPath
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
	})
}

// Parse source directly so platform and build-tagged tests are checked too.
func walkTestFiles(t *testing.T, check func(*token.FileSet, string, *ast.File)) {
	t.Helper()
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
		check(fset, path, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
