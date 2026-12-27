package fault

import (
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

func TestBedrockErrorDocsInSync(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path via runtime.Caller")
	}
	pkgDir := filepath.Dir(thisFile)
	repoRoot := filepath.Join(pkgDir, "..", "..", "..")

	docsPath := filepath.Join(repoRoot, "docs", "use", "compatibility.md")
	raw, err := os.ReadFile(docsPath)
	if err != nil {
		t.Fatalf("read %s: %v", docsPath, err)
	}

	bedrockSection, found := extractMarkdownSection(string(raw), "### Bedrock surface")
	if !found {
		t.Fatalf("section %q not found in %s", "### Bedrock surface", docsPath)
	}

	unaryExceptions := make(map[string]struct{})
	for _, exception := range bedrockExceptionByCode {
		unaryExceptions[exception] = struct{}{}
	}
	if len(unaryExceptions) == 0 {
		t.Fatal("no canonical unary exception values found in bedrockExceptionByCode")
	}

	streamExceptions := parseBedrockStreamExceptionTypes(t, filepath.Join(pkgDir, "response_write.go"))
	if len(streamExceptions) == 0 {
		t.Fatal("no camelCase EventStream exception types found in bedrockStreamExceptionType")
	}

	for _, exception := range slices.Sorted(maps.Keys(unaryExceptions)) {
		if !strings.Contains(bedrockSection, exception) {
			t.Errorf("docs/use/compatibility.md Bedrock surface section is missing canonical unary X-Amzn-Errortype %q", exception)
		}
	}

	for _, exception := range streamExceptions {
		if !strings.Contains(bedrockSection, exception) {
			t.Errorf("docs/use/compatibility.md Bedrock surface section is missing EventStream :exception-type %q", exception)
		}
	}
}

func parseBedrockStreamExceptionTypes(t *testing.T, responseWritePath string) []string {
	t.Helper()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, responseWritePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", responseWritePath, err)
	}

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if candidate, ok := decl.(*ast.FuncDecl); ok && candidate.Name.Name == "bedrockStreamExceptionType" {
			fn = candidate
			break
		}
	}
	if fn == nil || fn.Body == nil {
		t.Fatalf("func bedrockStreamExceptionType not found in %s", responseWritePath)
	}

	seen := make(map[string]struct{})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, expr := range ret.Results {
			lit, ok := expr.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			val, err := strconv.Unquote(lit.Value)
			if err == nil && val != "" {
				seen[val] = struct{}{}
			}
		}
		return true
	})

	return slices.Sorted(maps.Keys(seen))
}

func extractMarkdownSection(markdown, heading string) (string, bool) {
	level := markdownHeadingLevel(heading)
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
		if nextLevel := markdownHeadingLevel(trimmed); nextLevel > 0 && nextLevel <= level {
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

func markdownHeadingLevel(line string) int {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0
	}
	return level
}
