package mcp

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMCPDocsInSync(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path via runtime.Caller")
	}
	pkgDir := filepath.Dir(thisFile)
	repoRoot := filepath.Join(pkgDir, "..", "..")

	docsPath := filepath.Join(repoRoot, "docs", "use", "agents.md")
	raw, err := os.ReadFile(docsPath)
	if err != nil {
		t.Fatalf("read %s: %v", docsPath, err)
	}
	doc := string(raw)

	mcpSection, found := extractMarkdownSection(doc, "## Upstream MCP servers", "## ")
	if !found {
		t.Fatalf("section %q not found in %s", "## Upstream MCP servers", docsPath)
	}
	stdioSection, found := extractMarkdownSection(mcpSection, "### Experimental stdio executables", "### ")
	if !found {
		t.Fatalf("subsection %q not found in %s", "### Experimental stdio executables", docsPath)
	}

	streamableCodes := parseStreamableHTTPErrorCodes(
		t,
		filepath.Join(pkgDir, "streamable.go"),
		filepath.Join(pkgDir, "server.go"),
	)
	if len(streamableCodes) == 0 {
		t.Fatal("no Streamable HTTP error codes found in serveStreamableHTTP")
	}

	upstreamErrorCodes := parseUpstreamErrorCodes(t, filepath.Join(pkgDir, "toolcall_response.go"))
	if len(upstreamErrorCodes) == 0 {
		t.Fatal("no upstream_error codes found in toolcall_response.go")
	}

	contentTypes := parseToolContentTypes(t, filepath.Join(pkgDir, "upstream", "transport.go"))
	if len(contentTypes) == 0 {
		t.Fatal("no ToolContent block types found in decodeToolResult")
	}

	for _, code := range streamableCodes {
		token := fmt.Sprintf("`%s`", code)
		if !strings.Contains(mcpSection, token) {
			t.Errorf("docs/use/agents.md MCP section is missing Streamable HTTP error code %q (expected %s)", code, token)
		}
	}

	for _, code := range upstreamErrorCodes {
		token := fmt.Sprintf("`%s`", code)
		if !strings.Contains(mcpSection, token) {
			t.Errorf("docs/use/agents.md MCP section is missing upstream error code/status %q (expected %s)", code, token)
		}
	}

	for _, blockType := range contentTypes {
		token := fmt.Sprintf("`%s`", blockType)
		if !strings.Contains(mcpSection, token) {
			t.Errorf("docs/use/agents.md MCP section is missing ToolContent block type %q (expected %s)", blockType, token)
		}
		if !strings.Contains(stdioSection, token) {
			t.Errorf("docs/use/agents.md stdio section is missing ToolContent block type %q (expected %s)", blockType, token)
		}
	}
}

func parseStreamableHTTPErrorCodes(t *testing.T, streamablePath, serverPath string) []string {
	t.Helper()

	apiErrors := parseAPIErrorVarCodes(t, serverPath)

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, streamablePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", streamablePath, err)
	}

	fn := findFuncDecl(file, "serveStreamableHTTP")
	if fn == nil || fn.Body == nil {
		t.Fatalf("func serveStreamableHTTP not found in %s", streamablePath)
	}

	localStrings := make(map[string]map[string]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, lhs := range assign.Lhs {
			ident, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			if val, ok := parseStringLit(assign.Rhs[i]); ok {
				if localStrings[ident.Name] == nil {
					localStrings[ident.Name] = make(map[string]struct{})
				}
				localStrings[ident.Name][val] = struct{}{}
			}
		}
		return true
	})

	seen := make(map[string]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			ident, ok := node.Type.(*ast.Ident)
			if !ok || ident.Name != "rpcErrorData" {
				return true
			}
			codeExpr := compositeFieldExpr(node, "Code")
			if codeExpr == nil {
				return true
			}
			if val, ok := parseStringLit(codeExpr); ok {
				seen[val] = struct{}{}
			} else if varIdent, ok := codeExpr.(*ast.Ident); ok {
				for val := range localStrings[varIdent.Name] {
					seen[val] = struct{}{}
				}
			}
		case *ast.CallExpr:
			fun, ok := node.Fun.(*ast.Ident)
			if !ok || fun.Name != "failureRPC" || len(node.Args) < 3 {
				return true
			}
			if errIdent, ok := node.Args[2].(*ast.Ident); ok {
				if code, exists := apiErrors[errIdent.Name]; exists {
					seen[code] = struct{}{}
				}
			}
		}
		return true
	})

	return slices.Sorted(maps.Keys(seen))
}

func parseAPIErrorVarCodes(t *testing.T, serverPath string) map[string]string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, serverPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", serverPath, err)
	}

	codes := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				call, ok := vs.Values[i].(*ast.CallExpr)
				if !ok || len(call.Args) < 2 {
					continue
				}
				fun, ok := call.Fun.(*ast.Ident)
				if !ok || fun.Name != "fail" {
					continue
				}
				if code, ok := parseStringLit(call.Args[1]); ok {
					codes[name.Name] = code
				}
			}
		}
	}
	return codes
}

func parseUpstreamErrorCodes(t *testing.T, responsePath string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, responsePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", responsePath, err)
	}

	seen := make(map[string]struct{})
	if fn := findFuncDecl(file, "writeUpstreamError"); fn != nil && fn.Body != nil {
		collectCompositeCodeStrings(fn.Body, "toolCallError", seen)
	} else {
		t.Fatalf("func writeUpstreamError not found in %s", responsePath)
	}

	if fn := findFuncDecl(file, "writeSessionExecution"); fn != nil && fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expr := range cc.List {
				if ident, ok := expr.(*ast.Ident); ok && ident.Name == "UpstreamFailed" {
					for _, stmt := range cc.Body {
						collectCompositeCodeStrings(stmt, "rpcErrorData", seen)
					}
				}
			}
			return true
		})
	} else {
		t.Fatalf("func writeSessionExecution not found in %s", responsePath)
	}

	return slices.Sorted(maps.Keys(seen))
}

func collectCompositeCodeStrings(root ast.Node, typeName string, seen map[string]struct{}) {
	ast.Inspect(root, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		ident, ok := lit.Type.(*ast.Ident)
		if !ok || ident.Name != typeName {
			return true
		}
		if codeExpr := compositeFieldExpr(lit, "Code"); codeExpr != nil {
			if val, ok := parseStringLit(codeExpr); ok {
				seen[val] = struct{}{}
			}
		}
		return true
	})
}

func parseToolContentTypes(t *testing.T, transportPath string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, transportPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", transportPath, err)
	}

	fn := findFuncDecl(file, "decodeToolResult")
	if fn == nil || fn.Body == nil {
		t.Fatalf("func decodeToolResult not found in %s", transportPath)
	}

	seen := make(map[string]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		sel, ok := sw.Tag.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Type" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, expr := range cc.List {
				if val, ok := parseStringLit(expr); ok {
					seen[val] = struct{}{}
				}
			}
		}
		return false
	})

	return slices.Sorted(maps.Keys(seen))
}

func findFuncDecl(file *ast.File, name string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

func compositeFieldExpr(lit *ast.CompositeLit, fieldName string) ast.Expr {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == fieldName {
				return kv.Value
			}
		}
	}
	return nil
}

func parseStringLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	return val, err == nil
}

func extractMarkdownSection(markdown, heading, stopPrefix string) (string, bool) {
	var b strings.Builder
	inSection := false
	for line := range strings.SplitSeq(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inSection {
			if trimmed == heading {
				inSection = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, stopPrefix) {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if !inSection {
		return "", false
	}
	return b.String(), true
}
