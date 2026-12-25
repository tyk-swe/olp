package notifications

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var docScopeTokenRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

type notificationsOpenAPIDoc struct {
	Components struct {
		Schemas map[string]struct {
			Enum []string `json:"enum"`
		} `json:"schemas"`
	} `json:"components"`
}

func TestBudgetSubjectKindsDocumented(t *testing.T) {
	t.Parallel()

	root := findRepoRoot(t)

	specPath := filepath.Join(root, "management", "openapi", "notifications.json")
	specBytes, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read %s: %v", specPath, err)
	}
	var spec notificationsOpenAPIDoc
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		t.Fatalf("unmarshal %s: %v", specPath, err)
	}

	subjectKinds := spec.Components.Schemas["BudgetSubjectKind"].Enum
	if len(subjectKinds) == 0 {
		t.Fatal("expected BudgetSubjectKind enum values in management/openapi/notifications.json, found none")
	}

	obsDocPath := filepath.Join(root, "docs", "operate", "observability.md")
	docBytes, err := os.ReadFile(obsDocPath)
	if err != nil {
		t.Fatalf("read %s: %v", obsDocPath, err)
	}

	if problems := checkBudgetSubjectKindDocs(string(docBytes), subjectKinds); len(problems) > 0 {
		t.Errorf("docs/operate/observability.md is out of sync with BudgetSubjectKind in management/openapi/notifications.json:\n  - %s", strings.Join(problems, "\n  - "))
	}
}

func TestCheckBudgetSubjectKindDocs(t *testing.T) {
	t.Parallel()

	kinds := []string{"api_key", "budget_group", "installation", "organization", "project"}

	t.Run("passes when all subject kinds appear in budget.threshold row", func(t *testing.T) {
		t.Parallel()
		doc := "| Event | Fires when |\n| --- | --- |\n| `budget.threshold` | An `api_key`, `budget_group`, `installation`, `organization`, or `project` budget reaches a threshold |\n"
		if problems := checkBudgetSubjectKindDocs(doc, kinds); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
	})

	t.Run("detects omitted subject kinds", func(t *testing.T) {
		t.Parallel()
		doc := "| Event | Fires when |\n| --- | --- |\n| `budget.threshold` | An `api_key` or `budget_group` budget reaches a threshold |\n"
		problems := checkBudgetSubjectKindDocs(doc, kinds)
		if len(problems) != 3 {
			t.Fatalf("got %d problems (%v), want 3", len(problems), problems)
		}
		joined := strings.Join(problems, "\n")
		for _, want := range []string{"installation", "organization", "project"} {
			if !strings.Contains(joined, want) {
				t.Errorf("problems %q missing expected subject kind %q", joined, want)
			}
		}
	})

	t.Run("detects missing budget.threshold row", func(t *testing.T) {
		t.Parallel()
		doc := "| Event | Fires when |\n| --- | --- |\n| `budget.exhausted` | A budget is exhausted |\n"
		problems := checkBudgetSubjectKindDocs(doc, kinds)
		if len(problems) != 1 || !strings.Contains(problems[0], "budget.threshold") {
			t.Fatalf("got problems=%v, want missing budget.threshold row error", problems)
		}
	})
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root containing go.mod")
		}
		dir = parent
	}
}

func checkBudgetSubjectKindDocs(markdown string, subjectKinds []string) []string {
	row, ok := findEventRow(markdown, "budget.threshold")
	if !ok {
		return []string{"missing `budget.threshold` event table row in docs/operate/observability.md"}
	}

	documented := make(map[string]struct{})
	for _, match := range docScopeTokenRe.FindAllStringSubmatch(row, -1) {
		documented[match[1]] = struct{}{}
	}

	var missing []string
	for _, kind := range subjectKinds {
		if _, ok := documented[kind]; !ok {
			missing = append(missing, kind)
		}
	}
	slices.Sort(missing)

	problems := make([]string, 0, len(missing))
	for _, kind := range missing {
		problems = append(problems, fmt.Sprintf("missing BudgetSubjectKind %q from `budget.threshold` row", kind))
	}
	return problems
}

func findEventRow(markdown, event string) (string, bool) {
	prefix := "| `" + event + "` |"
	for line := range strings.SplitSeq(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}
