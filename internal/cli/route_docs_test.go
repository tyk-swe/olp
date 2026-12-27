package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/management"
)

type routeDocsContract struct {
	batchEndpoint             string
	batchOperationID          string
	batchCLICommand           string
	batchAPICommand           string
	conflictPolicies          []string
	listEndpoint              string
	listOperationID           string
	listCLICommand            string
	listQueryFilters          []string
	slugMaxLength             int
	slugPattern               string
	uncatalogedModelsPolicies []string
}

func TestRouteContractDocsInSync(t *testing.T) {
	t.Parallel()

	contract := loadRouteDocsContract(t)

	routingPath := filepath.Join("..", "..", "docs", "use", "routing.md")
	routingRaw, err := os.ReadFile(routingPath)
	if err != nil {
		t.Fatalf("read %s: %v", routingPath, err)
	}

	automationPath := filepath.Join("..", "..", "docs", "operate", "automation.md")
	automationRaw, err := os.ReadFile(automationPath)
	if err != nil {
		t.Fatalf("read %s: %v", automationPath, err)
	}

	if problems := checkRouteContractDocs(string(routingRaw), string(automationRaw), contract); len(problems) > 0 {
		t.Errorf("route documentation is out of sync with management contract:\n  - %s", strings.Join(problems, "\n  - "))
	}
}

func TestCheckRouteContractDocs(t *testing.T) {
	t.Parallel()

	contract := loadRouteDocsContract(t)

	validRouting := strings.Join([]string{
		"A slug is 1 to 256 bytes, optionally ending with `/*` for wildcard prefix routes.",
		"Wildcard routes support `uncataloged_models` values `catalog_only` and `allow_uncataloged`, and `expose_upstream_models` catalog expansion.",
		"Use `POST /api/v1/routes/batch` (`create_routes_batch`) with `conflict_policy` values `fail` and `skip_existing`.",
		"Use `GET /api/v1/routes` (`list_routes`) with query filters `q`, `status`, and `project_id`.",
	}, "\n")
	validAutomation := strings.Join([]string{
		"olp routes create-routes-batch --body-file routes-batch.json --idempotency-key KEY",
		"olp api create_routes_batch --body-file routes-batch.json --idempotency-key KEY",
		"olp routes list --query q=assistant --query status=active --query project_id=installation --all-pages=true",
	}, "\n")

	t.Run("passes when all required tokens are documented", func(t *testing.T) {
		t.Parallel()
		if problems := checkRouteContractDocs(validRouting, validAutomation, contract); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
	})

	t.Run("detects missing route batch, filter, slug, and wildcard tokens", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name       string
			routing    string
			automation string
			wantSubstr string
		}{
			{
				name:       "missing batch endpoint in routing.md",
				routing:    strings.ReplaceAll(validRouting, "POST /api/v1/routes/batch", ""),
				automation: validAutomation,
				wantSubstr: "POST /api/v1/routes/batch",
			},
			{
				name:       "missing conflict_policy enum value in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`skip_existing`", ""),
				automation: validAutomation,
				wantSubstr: "`skip_existing`",
			},
			{
				name:       "missing list endpoint in routing.md",
				routing:    strings.ReplaceAll(validRouting, "GET /api/v1/routes", ""),
				automation: validAutomation,
				wantSubstr: "GET /api/v1/routes",
			},
			{
				name:       "missing list query filter in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`project_id`", ""),
				automation: validAutomation,
				wantSubstr: "`project_id`",
			},
			{
				name:       "stale 1 to 100 bytes slug rule in routing.md",
				routing:    validRouting + "\nA slug is 1 to 100 bytes.",
				automation: validAutomation,
				wantSubstr: "1 to 100 bytes",
			},
			{
				name:       "missing 256-byte slug limit in routing.md",
				routing:    strings.ReplaceAll(validRouting, "1 to 256 bytes", ""),
				automation: validAutomation,
				wantSubstr: "1 to 256 bytes",
			},
			{
				name:       "missing trailing wildcard suffix in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`/*`", ""),
				automation: validAutomation,
				wantSubstr: "`/*`",
			},
			{
				name:       "missing uncataloged_models field in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`uncataloged_models`", ""),
				automation: validAutomation,
				wantSubstr: "`uncataloged_models`",
			},
			{
				name:       "missing uncataloged_models enum value in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`allow_uncataloged`", ""),
				automation: validAutomation,
				wantSubstr: "`allow_uncataloged`",
			},
			{
				name:       "missing expose_upstream_models in routing.md",
				routing:    strings.ReplaceAll(validRouting, "`expose_upstream_models`", ""),
				automation: validAutomation,
				wantSubstr: "`expose_upstream_models`",
			},
			{
				name:       "missing CLI batch subcommand in automation.md",
				routing:    validRouting,
				automation: strings.ReplaceAll(validAutomation, "olp routes create-routes-batch", ""),
				wantSubstr: "olp routes create-routes-batch",
			},
			{
				name:       "missing CLI api batch command in automation.md",
				routing:    validRouting,
				automation: strings.ReplaceAll(validAutomation, "olp api create_routes_batch", ""),
				wantSubstr: "olp api create_routes_batch",
			},
			{
				name:       "missing CLI list filter flag in automation.md",
				routing:    validRouting,
				automation: strings.ReplaceAll(validAutomation, "--query status=active", ""),
				wantSubstr: "--query status=",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				problems := checkRouteContractDocs(tc.routing, tc.automation, contract)
				if len(problems) == 0 {
					t.Fatalf("expected drift failure mentioning %q, got none", tc.wantSubstr)
				}
				joined := strings.Join(problems, "\n")
				if !strings.Contains(joined, tc.wantSubstr) {
					t.Errorf("problems %q missing expected substring %q", joined, tc.wantSubstr)
				}
			})
		}
	})
}

func loadRouteDocsContract(t *testing.T) routeDocsContract {
	t.Helper()

	var createOp, batchOp, listOp management.Operation
	var hasCreate, hasBatch, hasList bool
	for _, op := range management.Operations() {
		switch op.Name {
		case "create_route":
			createOp = op
			hasCreate = true
		case "create_routes_batch":
			batchOp = op
			hasBatch = true
		case "list_routes":
			listOp = op
			hasList = true
		}
	}
	if !hasCreate {
		t.Fatal("management.Operations() missing create_route")
	}
	if !hasBatch {
		t.Fatal("management.Operations() missing create_routes_batch")
	}
	if !hasList {
		t.Fatal("management.Operations() missing list_routes")
	}

	conflictPolicies := extractBodyPropertyEnum(t, batchOp.Name, batchOp.InputSchema, "conflict_policy")
	if len(conflictPolicies) == 0 {
		t.Fatal("create_routes_batch InputSchema missing conflict_policy enum values")
	}

	slugMaxLength, slugPattern := extractSlugConstraints(t, createOp.Name, createOp.InputSchema)
	if slugMaxLength <= 0 {
		t.Fatal("create_route InputSchema missing slug maxLength")
	}
	if slugPattern == "" {
		t.Fatal("create_route InputSchema missing slug pattern")
	}

	uncatalogedModelsPolicies := extractBodyPropertyEnum(t, createOp.Name, createOp.InputSchema, "uncataloged_models")
	if len(uncatalogedModelsPolicies) == 0 {
		t.Fatal("create_route InputSchema missing uncataloged_models enum values")
	}

	var listQueryFilters []string
	for _, param := range listOp.Parameters {
		if param.In != "query" || param.Name == "cursor" || param.Name == "limit" {
			continue
		}
		listQueryFilters = append(listQueryFilters, param.Name)
	}
	slices.Sort(listQueryFilters)
	if len(listQueryFilters) == 0 {
		t.Fatal("list_routes missing non-pagination query parameters")
	}

	return routeDocsContract{
		batchEndpoint:             fmt.Sprintf("%s %s", strings.ToUpper(batchOp.Method), batchOp.Path),
		batchOperationID:          batchOp.Name,
		batchCLICommand:           fmt.Sprintf("olp %s %s", batchOp.Group, commandName(batchOp)),
		batchAPICommand:           fmt.Sprintf("olp api %s", batchOp.Name),
		conflictPolicies:          conflictPolicies,
		listEndpoint:              fmt.Sprintf("%s %s", strings.ToUpper(listOp.Method), listOp.Path),
		listOperationID:           listOp.Name,
		listCLICommand:            fmt.Sprintf("olp %s %s", listOp.Group, commandName(listOp)),
		listQueryFilters:          listQueryFilters,
		slugMaxLength:             slugMaxLength,
		slugPattern:               slugPattern,
		uncatalogedModelsPolicies: uncatalogedModelsPolicies,
	}
}

func resolveBodyPropertySchema(t *testing.T, opName string, rawSchema json.RawMessage, propName string) map[string]any {
	t.Helper()

	var root map[string]any
	if err := json.Unmarshal(rawSchema, &root); err != nil {
		t.Fatalf("unmarshal %s InputSchema: %v", opName, err)
	}

	defs, _ := root["$defs"].(map[string]any)
	resolve := func(node any) map[string]any {
		obj, _ := node.(map[string]any)
		for range 8 {
			if obj == nil {
				return nil
			}
			ref, ok := obj["$ref"].(string)
			if !ok {
				return obj
			}
			name, ok := strings.CutPrefix(ref, "#/$defs/")
			if !ok {
				t.Fatalf("unsupported schema $ref %q", ref)
			}
			obj, _ = defs[name].(map[string]any)
		}
		return obj
	}

	props, _ := root["properties"].(map[string]any)
	body := resolve(props["body"])
	if body == nil {
		t.Fatalf("%s InputSchema missing properties.body", opName)
	}
	bodyProps, _ := body["properties"].(map[string]any)
	prop := resolve(bodyProps[propName])
	if prop == nil {
		t.Fatalf("%s body schema missing %s", opName, propName)
	}
	return prop
}

func extractBodyPropertyEnum(t *testing.T, opName string, rawSchema json.RawMessage, propName string) []string {
	t.Helper()

	prop := resolveBodyPropertySchema(t, opName, rawSchema, propName)
	rawEnum, _ := prop["enum"].([]any)
	values := make([]string, 0, len(rawEnum))
	for _, entry := range rawEnum {
		if s, ok := entry.(string); ok {
			values = append(values, s)
		}
	}
	slices.Sort(values)
	return values
}

func extractSlugConstraints(t *testing.T, opName string, rawSchema json.RawMessage) (int, string) {
	t.Helper()

	slug := resolveBodyPropertySchema(t, opName, rawSchema, "slug")
	maxLenFloat, _ := slug["maxLength"].(float64)
	pattern, _ := slug["pattern"].(string)
	return int(maxLenFloat), pattern
}

func checkRouteContractDocs(routingDoc, automationDoc string, c routeDocsContract) []string {
	var problems []string

	requireInDoc := func(doc, docPath, token, label string) {
		if !strings.Contains(doc, token) {
			problems = append(problems, fmt.Sprintf("%s missing %s (%s)", docPath, label, token))
		}
	}
	forbidInDoc := func(doc, docPath, token, label string) {
		if strings.Contains(doc, token) {
			problems = append(problems, fmt.Sprintf("%s contains stale %s (%s)", docPath, label, token))
		}
	}

	forbidInDoc(routingDoc, "docs/use/routing.md", "1 to 100 bytes", "route slug length rule")
	requireInDoc(routingDoc, "docs/use/routing.md", fmt.Sprintf("1 to %d bytes", c.slugMaxLength), "route slug length rule")
	if strings.Contains(c.slugPattern, "/*") || strings.Contains(c.slugPattern, "/[*]") {
		requireInDoc(routingDoc, "docs/use/routing.md", "`/*`", "wildcard prefix route suffix")
	}
	requireInDoc(routingDoc, "docs/use/routing.md", "`uncataloged_models`", "wildcard uncataloged_models field")
	for _, policy := range c.uncatalogedModelsPolicies {
		requireInDoc(routingDoc, "docs/use/routing.md", "`"+policy+"`", "uncataloged_models enum value")
	}
	requireInDoc(routingDoc, "docs/use/routing.md", "`expose_upstream_models`", "wildcard catalog expansion flag")

	requireInDoc(routingDoc, "docs/use/routing.md", c.batchEndpoint, "batch route endpoint")
	requireInDoc(routingDoc, "docs/use/routing.md", "`"+c.batchOperationID+"`", "batch route operationId")
	requireInDoc(routingDoc, "docs/use/routing.md", "`conflict_policy`", "batch conflict_policy field")
	for _, policy := range c.conflictPolicies {
		requireInDoc(routingDoc, "docs/use/routing.md", "`"+policy+"`", "conflict_policy enum value")
	}

	requireInDoc(routingDoc, "docs/use/routing.md", c.listEndpoint, "list routes endpoint")
	requireInDoc(routingDoc, "docs/use/routing.md", "`"+c.listOperationID+"`", "list routes operationId")
	for _, filter := range c.listQueryFilters {
		requireInDoc(routingDoc, "docs/use/routing.md", "`"+filter+"`", "list_routes query filter")
	}

	requireInDoc(automationDoc, "docs/operate/automation.md", c.batchCLICommand, "batch route CLI command")
	requireInDoc(automationDoc, "docs/operate/automation.md", c.batchAPICommand, "batch route API CLI command")
	requireInDoc(automationDoc, "docs/operate/automation.md", c.listCLICommand, "list routes CLI command")
	for _, filter := range c.listQueryFilters {
		requireInDoc(automationDoc, "docs/operate/automation.md", "--query "+filter+"=", "list_routes CLI query flag")
	}

	return problems
}
