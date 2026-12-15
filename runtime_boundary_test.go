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

// Workflow logic must stay in Go. Native model processes belong to the SDK;
// this module may invoke git/gh and the closed project-tool recipe constructor,
// with argument arrays and no shell. Setup may inspect PATH with LookPath,
// which does not start a subprocess. All process constructors keep the same gate.
func TestProductionProcessBoundary(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			if d.Name() == "upstream" || d.Name() == ".git" || d.Name() == "candidate-source" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, e := parser.ParseFile(fset, path, nil, 0)
		if e != nil {
			return e
		}
		execAlias := ""
		for _, i := range file.Imports {
			p, _ := strconv.Unquote(i.Path.Value)
			if p == "syscall" && filepath.ToSlash(path) != "internal/storage/storage.go" && filepath.ToSlash(path) != "internal/workflow/project_process.go" {
				t.Errorf("%s: process syscalls must not bypass the command boundary", path)
			}
			if p == "os/exec" {
				execAlias = "exec"
				if i.Name != nil {
					execAlias = i.Name.Name
					if execAlias == "." || execAlias == "_" {
						t.Errorf("%s: disallowed exec import alias", path)
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			s, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := s.X.(*ast.Ident)
			if !ok {
				return true
			}
			if id.Name == "os" && s.Sel.Name == "StartProcess" {
				t.Errorf("%s: os.StartProcess bypasses runtime boundary", fset.Position(s.Pos()))
			}
			if id.Name == "syscall" && filepath.ToSlash(path) == "internal/workflow/project_process.go" {
				switch s.Sel.Name {
				case "SysProcAttr", "Kill", "SIGKILL", "ESRCH":
				default:
					t.Errorf("%s: project lifecycle may only signal its process group", fset.Position(s.Pos()))
				}
			}
			if execAlias == "" || id.Name != execAlias {
				return true
			}
			if s.Sel.Name == "Cmd" && filepath.ToSlash(path) == "internal/workflow/project_process.go" {
				return true
			}
			if s.Sel.Name == "LookPath" && filepath.ToSlash(path) == "internal/config/setup.go" {
				return true
			}
			if s.Sel.Name != "CommandContext" {
				t.Errorf("%s: only explicit CommandContext allowed", fset.Position(s.Pos()))
				return true
			}
			return true
		})
		allowedProject := map[token.Pos]bool{}
		if filepath.ToSlash(path) == "internal/workflow/project_process.go" {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "projectProcessCommand" {
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							allowedProject[call.Pos()] = true
						}
						return true
					})
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != execAlias || execAlias == "" {
				return true
			}
			if sel.Sel.Name == "LookPath" && filepath.ToSlash(path) == "internal/config/setup.go" {
				if len(call.Args) != 1 {
					t.Errorf("%s: setup lookup requires one PATH name", path)
				}
				return true
			}
			if len(call.Args) < 2 {
				t.Errorf("%s: missing literal executable", path)
				return true
			}
			literal, ok := call.Args[1].(*ast.BasicLit)
			if !ok {
				t.Errorf("%s: dynamic executable forbidden", path)
				return true
			}
			name, _ := strconv.Unquote(literal.Value)
			if (name == "go" || name == "gofmt" || name == "cargo") && allowedProject[call.Pos()] {
				return true
			}
			if name != "git" && name != "gh" {
				t.Errorf("%s: workflow subprocess %q forbidden", path, name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
