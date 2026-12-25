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
	batchEndpoint    string
	batchOperationID string
	batchCLICommand  string
	batchAPICommand  string
	conflictPolicies []string
	listEndpoint     string
	listOperationID  string
	listCLICommand   string
	listQueryFilters []string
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

	t.Run("detects missing route batch and filter tokens", func(t *testing.T) {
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

	var batchOp, listOp management.Operation
	var hasBatch, hasList bool
	for _, op := range management.Operations() {
		switch op.Name {
		case "create_routes_batch":
			batchOp = op
			hasBatch = true
		case "list_routes":
			listOp = op
			hasList = true
		}
	}
	if !hasBatch {
		t.Fatal("management.Operations() missing create_routes_batch")
	}
	if !hasList {
		t.Fatal("management.Operations() missing list_routes")
	}

	conflictPolicies := extractConflictPolicyEnum(t, batchOp.InputSchema)
	if len(conflictPolicies) == 0 {
		t.Fatal("create_routes_batch InputSchema missing conflict_policy enum values")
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
		batchEndpoint:    fmt.Sprintf("%s %s", strings.ToUpper(batchOp.Method), batchOp.Path),
		batchOperationID: batchOp.Name,
		batchCLICommand:  fmt.Sprintf("olp %s %s", batchOp.Group, commandName(batchOp)),
		batchAPICommand:  fmt.Sprintf("olp api %s", batchOp.Name),
		conflictPolicies: conflictPolicies,
		listEndpoint:     fmt.Sprintf("%s %s", strings.ToUpper(listOp.Method), listOp.Path),
		listOperationID:  listOp.Name,
		listCLICommand:   fmt.Sprintf("olp %s %s", listOp.Group, commandName(listOp)),
		listQueryFilters: listQueryFilters,
	}
}

func extractConflictPolicyEnum(t *testing.T, rawSchema json.RawMessage) []string {
	t.Helper()

	var root map[string]any
	if err := json.Unmarshal(rawSchema, &root); err != nil {
		t.Fatalf("unmarshal create_routes_batch InputSchema: %v", err)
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
		t.Fatal("create_routes_batch InputSchema missing properties.body")
	}
	bodyProps, _ := body["properties"].(map[string]any)
	policy := resolve(bodyProps["conflict_policy"])
	if policy == nil {
		t.Fatal("create_routes_batch body schema missing conflict_policy")
	}
	rawEnum, _ := policy["enum"].([]any)
	values := make([]string, 0, len(rawEnum))
	for _, entry := range rawEnum {
		if s, ok := entry.(string); ok {
			values = append(values, s)
		}
	}
	slices.Sort(values)
	return values
}

func checkRouteContractDocs(routingDoc, automationDoc string, c routeDocsContract) []string {
	var problems []string

	requireInDoc := func(doc, docPath, token, label string) {
		if !strings.Contains(doc, token) {
			problems = append(problems, fmt.Sprintf("%s missing %s (%s)", docPath, label, token))
		}
	}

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
