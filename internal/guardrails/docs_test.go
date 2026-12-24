package guardrails

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestGuardrailsDocsMatchDetectorCategories(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "use", "guardrails.md"))
	if err != nil {
		t.Fatalf("read guardrails docs: %v", err)
	}
	doc := string(raw)

	secretDocs := documentedRowCategories(t, doc, "builtin.secrets")
	wantSecrets := slices.Sorted(maps.Keys(secretPatterns))
	gotSecrets := slices.Clone(secretDocs)
	slices.Sort(gotSecrets)
	if !slices.Equal(gotSecrets, wantSecrets) {
		t.Fatalf("docs/use/guardrails.md builtin.secrets categories = %v, want %v", gotSecrets, wantSecrets)
	}
	payload, err := json.Marshal(entityConfig{Categories: secretDocs})
	if err != nil {
		t.Fatalf("marshal documented secret categories: %v", err)
	}
	if _, err := compileEntities(secretPatterns)(payload); err != nil {
		t.Fatalf("compileEntities(secretPatterns) rejected documented categories %v: %v", secretDocs, err)
	}

	piiDocs := documentedRowCategories(t, doc, "builtin.pii")
	wantPII := append(slices.Sorted(maps.Keys(piiPatterns)), "pii.custom")
	slices.Sort(wantPII)
	gotPII := slices.Clone(piiDocs)
	slices.Sort(gotPII)
	if !slices.Equal(gotPII, wantPII) {
		t.Fatalf("docs/use/guardrails.md builtin.pii categories = %v, want %v", gotPII, wantPII)
	}
}

func documentedRowCategories(t *testing.T, doc, evaluator string) []string {
	t.Helper()
	rowPrefix := "| `" + evaluator + "` |"
	for line := range strings.SplitSeq(doc, "\n") {
		if !strings.HasPrefix(line, rowPrefix) {
			continue
		}
		start := strings.Index(line, "`categories` (")
		if start < 0 {
			t.Fatalf("%s row does not list categories: %s", evaluator, line)
		}
		rest := line[start+len("`categories` ("):]
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			t.Fatalf("%s row has unterminated categories list: %s", evaluator, line)
		}
		matches := regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(rest[:end], -1)
		categories := make([]string, 0, len(matches))
		for _, m := range matches {
			categories = append(categories, m[1])
		}
		return categories
	}
	t.Fatalf("row %q not found in docs/use/guardrails.md", rowPrefix)
	return nil
}
