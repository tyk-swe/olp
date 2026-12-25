package budgets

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

var docIdentifierRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

type openAPIDocument struct {
	Components struct {
		Schemas map[string]openAPISchema `json:"schemas"`
	} `json:"components"`
}

type openAPISchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
}

type budgetDocField struct {
	name   string
	source string
}

func TestBudgetPolicyFieldsDocumented(t *testing.T) {
	t.Parallel()

	root := findRepoRoot(t)

	sharedDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "shared.json"))
	apiKeysDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "api-keys.json"))
	budgetGroupsDoc := loadOpenAPIDocument(t, filepath.Join(root, "management", "openapi", "budget-groups.json"))

	requiredFields := collectOpenAPIBudgetFields(t, sharedDoc, apiKeysDoc, budgetGroupsDoc)
	if len(requiredFields) == 0 {
		t.Fatal("expected to discover budget policy fields in OpenAPI specs, found none")
	}

	accessDocPath := filepath.Join(root, "docs", "use", "access.md")
	raw, err := os.ReadFile(accessDocPath)
	if err != nil {
		t.Fatalf("read %s: %v", accessDocPath, err)
	}

	documented := extractDocumentedIdentifiers(string(raw))
	if missing := findUndocumentedBudgetFields(requiredFields, documented); len(missing) > 0 {
		var b strings.Builder
		b.WriteString("undocumented OpenAPI budget fields (add them to docs/use/access.md):\n")
		for _, item := range missing {
			fmt.Fprintf(&b, "  - %s (from %s)\n", item.name, item.source)
		}
		t.Error(b.String())
	}
}

func TestFindUndocumentedBudgetFields(t *testing.T) {
	t.Parallel()

	required := []budgetDocField{
		{name: "cost_basis", source: "management/openapi/shared.json#BudgetPolicy"},
		{name: "enforcement_mode", source: "management/openapi/shared.json#BudgetPolicy"},
		{name: "subject_id", source: "management/openapi/shared.json#AggregateBudget"},
	}

	t.Run("passes when all required fields are documented", func(t *testing.T) {
		t.Parallel()
		documented := extractDocumentedIdentifiers("Policies accept `cost_basis` and `enforcement_mode`, and responses include `subject_id`.")
		if missing := findUndocumentedBudgetFields(required, documented); len(missing) > 0 {
			t.Fatalf("got missing=%v, want none", missing)
		}
	})

	t.Run("detects omitted budget fields", func(t *testing.T) {
		t.Parallel()
		documented := extractDocumentedIdentifiers("Policies accept `cost_basis`.")
		missing := findUndocumentedBudgetFields(required, documented)
		if len(missing) != 2 {
			t.Fatalf("got missing=%v, want 2 missing fields", missing)
		}
		if missing[0].name != "enforcement_mode" || missing[1].name != "subject_id" {
			t.Fatalf("got missing=%v, want [enforcement_mode subject_id]", missing)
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

func loadOpenAPIDocument(t *testing.T, path string) openAPIDocument {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc openAPIDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return doc
}

func collectOpenAPIBudgetFields(t *testing.T, sharedDoc, apiKeysDoc, budgetGroupsDoc openAPIDocument) []budgetDocField {
	t.Helper()

	seen := make(map[string]string)
	addField := func(name, source string) {
		if _, exists := seen[name]; !exists {
			seen[name] = source
		}
	}

	budgetPolicy, ok := sharedDoc.Components.Schemas["BudgetPolicy"]
	if !ok {
		t.Fatal("management/openapi/shared.json missing components.schemas.BudgetPolicy")
	}
	for prop := range budgetPolicy.Properties {
		addField(prop, "management/openapi/shared.json#BudgetPolicy")
	}

	aggregateBudget, ok := sharedDoc.Components.Schemas["AggregateBudget"]
	if !ok {
		t.Fatal("management/openapi/shared.json missing components.schemas.AggregateBudget")
	}
	if _, ok := aggregateBudget.Properties["subject_id"]; !ok {
		t.Fatal("management/openapi/shared.json#AggregateBudget missing subject_id property")
	}
	addField("subject_id", "management/openapi/shared.json#AggregateBudget")

	for _, schemaName := range []string{"ApiKeyDetailResponse", "CreateApiKeyRequest", "UpdateApiKeyRequest"} {
		schema, ok := apiKeysDoc.Components.Schemas[schemaName]
		if !ok {
			t.Fatalf("management/openapi/api-keys.json missing components.schemas.%s", schemaName)
		}
		for _, prop := range []string{"cost_basis", "enforcement_mode"} {
			if _, ok := schema.Properties[prop]; !ok {
				t.Fatalf("management/openapi/api-keys.json#%s missing %s property", schemaName, prop)
			}
			addField(prop, "management/openapi/api-keys.json#"+schemaName)
		}
	}

	for _, schemaName := range []string{"BudgetGroupDetailResponse", "CreateBudgetGroupRequest", "UpdateBudgetGroupRequest"} {
		schema, ok := budgetGroupsDoc.Components.Schemas[schemaName]
		if !ok {
			t.Fatalf("management/openapi/budget-groups.json missing components.schemas.%s", schemaName)
		}
		for _, prop := range []string{"cost_basis", "enforcement_mode"} {
			if _, ok := schema.Properties[prop]; !ok {
				t.Fatalf("management/openapi/budget-groups.json#%s missing %s property", schemaName, prop)
			}
			addField(prop, "management/openapi/budget-groups.json#"+schemaName)
		}
	}

	fields := make([]budgetDocField, 0, len(seen))
	for name, source := range seen {
		fields = append(fields, budgetDocField{name: name, source: source})
	}
	slices.SortFunc(fields, func(a, b budgetDocField) int {
		return strings.Compare(a.name, b.name)
	})
	return fields
}

func extractDocumentedIdentifiers(markdown string) map[string]struct{} {
	documented := make(map[string]struct{})
	for _, match := range docIdentifierRe.FindAllStringSubmatch(markdown, -1) {
		documented[match[1]] = struct{}{}
	}
	return documented
}

func findUndocumentedBudgetFields(required []budgetDocField, documented map[string]struct{}) []budgetDocField {
	var missing []budgetDocField
	for _, item := range required {
		if _, ok := documented[item.name]; !ok {
			missing = append(missing, item)
		}
	}
	slices.SortFunc(missing, func(a, b budgetDocField) int {
		return strings.Compare(a.name, b.name)
	})
	return missing
}
