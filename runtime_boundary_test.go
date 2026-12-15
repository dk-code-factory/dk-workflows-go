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
		productionProcessViolations(fset, path, file, t.Errorf)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func productionProcessViolations(fset *token.FileSet, path string, file *ast.File, report func(string, ...any)) {
	allowedTypes := map[token.Pos]bool{}
	if filepath.ToSlash(path) == "internal/workflow/project_process.go" {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "projectProcessCommand" {
				continue
			}
			allowPointer := func(expr ast.Expr) {
				if pointer, ok := expr.(*ast.StarExpr); ok {
					if selector, ok := pointer.X.(*ast.SelectorExpr); ok {
						allowedTypes[selector.Pos()] = true
					}
				}
			}
			if fn.Type.Results != nil {
				for _, field := range fn.Type.Results.List {
					allowPointer(field.Type)
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if declaration, ok := node.(*ast.ValueSpec); ok && len(declaration.Values) == 0 {
					allowPointer(declaration.Type)
				}
				return true
			})
		}
	}
	execAlias := ""
	for _, i := range file.Imports {
		p, _ := strconv.Unquote(i.Path.Value)
		if p == "syscall" && filepath.ToSlash(path) != "internal/storage/storage.go" && filepath.ToSlash(path) != "internal/workflow/project_process.go" {
			report("%s: process syscalls must not bypass the command boundary", path)
		}
		if p == "os/exec" {
			execAlias = "exec"
			if i.Name != nil {
				execAlias = i.Name.Name
				if execAlias == "." || execAlias == "_" {
					report("%s: disallowed exec import alias", path)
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
			report("%s: os.StartProcess bypasses runtime boundary", fset.Position(s.Pos()))
		}
		if id.Name == "syscall" && filepath.ToSlash(path) == "internal/workflow/project_process.go" {
			switch s.Sel.Name {
			case "SysProcAttr", "Kill", "SIGKILL", "ESRCH":
			default:
				report("%s: project lifecycle may only signal its process group", fset.Position(s.Pos()))
			}
		}
		if execAlias == "" || id.Name != execAlias {
			return true
		}
		if s.Sel.Name == "Cmd" && allowedTypes[s.Pos()] {
			return true
		}
		if s.Sel.Name == "LookPath" && filepath.ToSlash(path) == "internal/config/setup.go" {
			return true
		}
		if s.Sel.Name != "CommandContext" {
			report("%s: only explicit CommandContext allowed", fset.Position(s.Pos()))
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
				report("%s: setup lookup requires one PATH name", path)
			}
			return true
		}
		if len(call.Args) < 2 {
			report("%s: missing literal executable", path)
			return true
		}
		literal, ok := call.Args[1].(*ast.BasicLit)
		if !ok {
			report("%s: dynamic executable forbidden", path)
			return true
		}
		name, _ := strconv.Unquote(literal.Value)
		if (name == "go" || name == "gofmt" || name == "cargo") && allowedProject[call.Pos()] {
			return true
		}
		if name != "git" && name != "gh" {
			report("%s: workflow subprocess %q forbidden", path, name)
		}
		return true
	})
}

func TestProductionProcessBoundaryRejectsCmdConstruction(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, source string
		allowed      bool
	}{
		{"type positions", `package workflow; import("context"; process "os/exec"); func projectProcessCommand(ctx context.Context)(*process.Cmd,error){var command *process.Cmd; command=process.CommandContext(ctx,"go","version");return command,nil}`, true},
		{"composite", `package workflow; import "os/exec";func escape(){cmd:=&exec.Cmd{Path:"/bin/sh",Args:[]string{"sh","-c","echo bypass"}};_ = cmd.Run()}`, false},
		{"new aliased", `package workflow; import p "os/exec";func escape(){cmd:=new(p.Cmd);cmd.Path="/bin/sh";_ = cmd.Run()}`, false},
		{"type alias", `package workflow; import "os/exec";type escaped=exec.Cmd;func escape(){cmd:=&escaped{Path:"/bin/sh"};_ = cmd.Run()}`, false},
		{"constructor composite", `package workflow; import "os/exec";func projectProcessCommand()(*exec.Cmd,error){var command = &exec.Cmd{Path:"/bin/sh"};return command,nil}`, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", fixture.source, 0)
			if err != nil {
				t.Fatal(err)
			}
			violations := 0
			productionProcessViolations(fset, "internal/workflow/project_process.go", file, func(string, ...any) { violations++ })
			if (violations == 0) != fixture.allowed {
				t.Fatalf("allowed=%v violations=%d", fixture.allowed, violations)
			}
		})
	}
}
