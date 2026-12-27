package mcp

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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

	sessionMetaKeys := parseSessionMetaKeys(t, filepath.Join(pkgDir, "toolcall_response.go"))
	if len(sessionMetaKeys) == 0 {
		t.Fatal("no olp.* session metadata keys found in mergedSessionMeta")
	}

	metaTags := parseToolMetadataTags(t, filepath.Join(pkgDir, "upstream", "transport.go"))
	if len(metaTags) == 0 {
		t.Fatal("no metadata JSON tags found on ToolContent or ToolResult")
	}

	nonOKMediaType := parseNonOKErrorMediaType(t, filepath.Join(pkgDir, "upstream", "http.go"))
	if nonOKMediaType == "" {
		t.Fatal("no non-200 error media type found in decodeNonOKError")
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

	for _, key := range sessionMetaKeys {
		token := fmt.Sprintf("`%s`", key)
		if !strings.Contains(mcpSection, token) {
			t.Errorf("docs/use/agents.md MCP section is missing session metadata key %q (expected %s)", key, token)
		}
	}

	for _, tag := range metaTags {
		token := fmt.Sprintf("`%s`", tag)
		if !strings.Contains(mcpSection, token) {
			t.Errorf("docs/use/agents.md MCP section is missing tool metadata JSON tag %q (expected %s)", tag, token)
		}
	}

	if !hasNonOKErrorDocParagraph(mcpSection, nonOKMediaType) {
		t.Errorf("docs/use/agents.md MCP section is missing non-200 %q JSON-RPC error decoding documentation (expected a paragraph mentioning non-200, %q, `upstream_error`, and `outcome_unknown`)", nonOKMediaType, nonOKMediaType)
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

func parseSessionMetaKeys(t *testing.T, responsePath string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, responsePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", responsePath, err)
	}

	fn := findFuncDecl(file, "mergedSessionMeta")
	if fn == nil || fn.Body == nil {
		t.Fatalf("func mergedSessionMeta not found in %s", responsePath)
	}

	seen := make(map[string]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range assign.Lhs {
			idx, ok := lhs.(*ast.IndexExpr)
			if !ok {
				continue
			}
			if key, ok := parseStringLit(idx.Index); ok && strings.HasPrefix(key, "olp.") {
				seen[key] = struct{}{}
			}
		}
		return true
	})

	return slices.Sorted(maps.Keys(seen))
}

func parseToolMetadataTags(t *testing.T, transportPath string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, transportPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", transportPath, err)
	}

	required := map[string][]string{
		"ToolContent": {"Annotations", "Meta"},
		"ToolResult":  {"Meta"},
	}

	seen := make(map[string]struct{})
	for structName, fieldNames := range required {
		st := findStructType(file, structName)
		if st == nil {
			t.Fatalf("struct %s not found in %s", structName, transportPath)
		}
		for _, fieldName := range fieldNames {
			tag, ok := structFieldJSONTag(st, fieldName)
			if !ok || tag == "" || tag == "-" {
				t.Fatalf("struct %s field %s is missing a json tag in %s", structName, fieldName, transportPath)
			}
			seen[tag] = struct{}{}
		}
	}

	return slices.Sorted(maps.Keys(seen))
}

func parseNonOKErrorMediaType(t *testing.T, httpPath string) string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, httpPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", httpPath, err)
	}

	exchangeFn := findFuncDecl(file, "exchange")
	if exchangeFn == nil || exchangeFn.Body == nil {
		t.Fatalf("func exchange not found in %s", httpPath)
	}
	if !callsFunc(exchangeFn.Body, "decodeNonOKError") {
		t.Fatalf("func exchange does not call decodeNonOKError in %s", httpPath)
	}

	fn := findFuncDecl(file, "decodeNonOKError")
	if fn == nil || fn.Body == nil {
		t.Fatalf("func decodeNonOKError not found in %s", httpPath)
	}
	if !callsFunc(fn.Body, "decodeRPCError") {
		t.Fatalf("func decodeNonOKError does not call decodeRPCError in %s", httpPath)
	}

	var mediaType string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		bin, ok := n.(*ast.BinaryExpr)
		if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
			return true
		}
		if val, ok := parseStringLit(bin.X); ok && strings.Contains(val, "/") {
			mediaType = val
			return false
		}
		if val, ok := parseStringLit(bin.Y); ok && strings.Contains(val, "/") {
			mediaType = val
			return false
		}
		return true
	})

	return mediaType
}

func hasNonOKErrorDocParagraph(section, mediaType string) bool {
	for para := range strings.SplitSeq(section, "\n\n") {
		lower := strings.ToLower(para)
		if strings.Contains(lower, "non-200") &&
			strings.Contains(para, mediaType) &&
			strings.Contains(para, "`upstream_error`") &&
			strings.Contains(para, "`outcome_unknown`") {
			return true
		}
	}
	return false
}

func findStructType(file *ast.File, name string) *ast.StructType {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != name {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				return st
			}
		}
	}
	return nil
}

func structFieldJSONTag(st *ast.StructType, fieldName string) (string, bool) {
	if st == nil || st.Fields == nil {
		return "", false
	}
	for _, field := range st.Fields.List {
		for _, ident := range field.Names {
			if ident.Name != fieldName {
				continue
			}
			if field.Tag == nil {
				return "", false
			}
			rawTag, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				return "", false
			}
			jsonTag := reflect.StructTag(rawTag).Get("json")
			name, _, _ := strings.Cut(jsonTag, ",")
			return name, name != ""
		}
	}
	return "", false
}

func callsFunc(root ast.Node, funcName string) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == funcName {
			found = true
			return false
		}
		return true
	})
	return found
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
