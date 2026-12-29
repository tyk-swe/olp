package gateway_test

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

const (
	faultImportPath  = "github.com/tyk-swe/olp/internal/gateway/fault"
	kernelImportPath = "github.com/tyk-swe/olp/internal/gateway/kernel"
)

// TestRunScopedSurfaceErrorWriterGuardrail enforces that run-scoped surface
// handlers and kernel helpers route pre-commit error responses through
// (*kernel.Run).WriteSurfaceError or (*kernel.Run).StreamWriter rather than
// calling fault.WriteSurfaceError/fault.WriteError or constructing a bare
// fault.StreamWriter without Headers directly.
func TestRunScopedSurfaceErrorWriterGuardrail(t *testing.T) {
	t.Parallel()

	t.Run("surface packages", func(t *testing.T) {
		t.Parallel()
		pkgs := parsePackageDirs(t, "surface")
		for dir, files := range pkgs {
			runTypes := collectRunHoldingStructs(files)
			for _, pf := range files {
				checkSurfaceFile(t, dir, pf, runTypes)
			}
		}
	})

	t.Run("kernel package", func(t *testing.T) {
		t.Parallel()
		pkgs := parsePackageDirs(t, "kernel")
		allowed := map[string]bool{
			"response_headers.go": true, // (*Run).WriteSurfaceError definition
			"identity.go":         true, // pre-run unknown endpoint 404s
		}
		for _, files := range pkgs {
			for _, pf := range files {
				if allowed[filepath.Base(pf.path)] {
					continue
				}
				if pf.faultAlias == "" {
					continue
				}
				ast.Inspect(pf.file, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if name, isFault := faultWriteCall(call, pf.faultAlias); isFault {
						pos := pf.fset.Position(call.Pos())
						t.Errorf("%s:%d: direct %s.%s call in kernel package; use (*Run).WriteSurfaceError", pos.Filename, pos.Line, pf.faultAlias, name)
					}
					return true
				})
			}
		}
	})
}

type parsedFile struct {
	path        string
	fset        *token.FileSet
	file        *ast.File
	faultAlias  string
	kernelAlias string
}

func parsePackageDirs(t *testing.T, root string) map[string][]parsedFile {
	t.Helper()
	fset := token.NewFileSet()
	pkgs := map[string][]parsedFile{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		pf := parsedFile{
			path:        path,
			fset:        fset,
			file:        file,
			faultAlias:  importAlias(file, faultImportPath),
			kernelAlias: importAlias(file, kernelImportPath),
		}
		dir := filepath.Dir(path)
		pkgs[dir] = append(pkgs[dir], pf)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return pkgs
}

func importAlias(file *ast.File, target string) string {
	for _, imp := range file.Imports {
		val, err := strconv.Unquote(imp.Path.Value)
		if err != nil || val != target {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		parts := strings.Split(val, "/")
		return parts[len(parts)-1]
	}
	return ""
}

// collectRunHoldingStructs returns struct type names in a package that hold a
// *kernel.Run field directly or embed another struct in the package that does.
func collectRunHoldingStructs(files []parsedFile) map[string]bool {
	direct := map[string]bool{}
	embedded := map[string][]string{}
	for _, pf := range files {
		if pf.kernelAlias == "" {
			continue
		}
		for _, decl := range pf.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, field := range st.Fields.List {
					if isKernelRunType(field.Type, pf.kernelAlias) {
						direct[ts.Name.Name] = true
					}
					if len(field.Names) == 0 {
						if name := identTypeName(field.Type); name != "" {
							embedded[ts.Name.Name] = append(embedded[ts.Name.Name], name)
						}
					}
				}
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for name, deps := range embedded {
			if direct[name] {
				continue
			}
			for _, dep := range deps {
				if direct[dep] {
					direct[name] = true
					changed = true
					break
				}
			}
		}
	}
	return direct
}

func checkSurfaceFile(t *testing.T, _ string, pf parsedFile, runTypes map[string]bool) {
	t.Helper()
	if pf.faultAlias == "" {
		return
	}
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		runScoped := funcHasRunInScope(fn, pf.kernelAlias, runTypes)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				if runScoped {
					if name, isFault := faultWriteCall(node, pf.faultAlias); isFault {
						pos := pf.fset.Position(node.Pos())
						t.Errorf("%s:%d: direct %s.%s call in run-scoped function %s; use (*kernel.Run).WriteSurfaceError or Entry.Refuse", pos.Filename, pos.Line, pf.faultAlias, name, fn.Name.Name)
					}
				}
			case *ast.CompositeLit:
				if isFaultStreamWriterType(node.Type, pf.faultAlias) && !compositeLitHasKey(node, "Headers") {
					pos := pf.fset.Position(node.Pos())
					t.Errorf("%s:%d: bare %s.StreamWriter literal without Headers in %s; use (*kernel.Run).StreamWriter(w) or wire StreamHeaders.Error", pos.Filename, pos.Line, pf.faultAlias, fn.Name.Name)
				}
			}
			return true
		})
	}
}

func funcHasRunInScope(fn *ast.FuncDecl, kernelAlias string, runTypes map[string]bool) bool {
	if fn.Recv != nil {
		for _, field := range fn.Recv.List {
			if name := identTypeName(field.Type); name != "" && runTypes[name] {
				return true
			}
		}
	}
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			if kernelAlias != "" && isKernelRunType(field.Type, kernelAlias) {
				return true
			}
			if name := identTypeName(field.Type); name != "" && runTypes[name] {
				return true
			}
		}
	}
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.ValueSpec:
			if kernelAlias != "" && isKernelRunType(node.Type, kernelAlias) {
				found = true
				return false
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Enter", "EnterPrioritized", "EnterRetained", "StateBegin", "SessionCall", "NewRequest":
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

func isKernelRunType(expr ast.Expr, kernelAlias string) bool {
	if expr == nil || kernelAlias == "" {
		return false
	}
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == kernelAlias && sel.Sel.Name == "Run"
}

func identTypeName(expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func faultWriteCall(call *ast.CallExpr, faultAlias string) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != faultAlias {
		return "", false
	}
	if sel.Sel.Name == "WriteSurfaceError" || sel.Sel.Name == "WriteError" {
		return sel.Sel.Name, true
	}
	return "", false
}

func isFaultStreamWriterType(expr ast.Expr, faultAlias string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == faultAlias && sel.Sel.Name == "StreamWriter"
}

func compositeLitHasKey(lit *ast.CompositeLit, key string) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if ident, ok := kv.Key.(*ast.Ident); ok && ident.Name == key {
			return true
		}
	}
	return false
}
