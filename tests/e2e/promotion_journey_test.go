//go:build e2e

package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func releaseCount(s *service, owner *harness.Caller) int {
	response := s.Want(owner, "GET", "/api/v1/runtime-generations?limit=100", nil, nil, http.StatusOK)
	return len(items(response["items"]))
}

func testPromotionRoundTrip(t *testing.T, parent *service, owner *harness.Caller, fixture canaryFixture) {
	s := parent.withT(t)
	operator, templateID := s.seedPromotion(owner, fixture)
	templatePath := "/api/v1/route-templates/" + templateID
	templateBefore := s.Want(operator, "GET", templatePath, nil, nil, http.StatusOK)

	exported := s.Want(operator, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)
	document := exported["document"].(map[string]any)
	assertNormalizedDocument(t, document)
	testPromotionPolicyMembers(t, s, operator, document)
	assertExportedBillingImport(t, document)
	request := map[string]any{"document": document, "expected_digest": exported["digest"]}

	planned := s.Want(operator, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK)
	assertSettledPlan(t, planned)
	testPromotionCLIReview(t, s, operator, document)
	if planned["digest"] != exported["digest"] {
		t.Errorf("plan digest %v differs from export digest %v", planned["digest"], exported["digest"])
	}
	testPromotionRejectsUnusableTemplateProviders(t, s, operator, document)

	before := releaseCount(s, operator)
	s.Want(operator, "POST", "/api/v1/configuration/apply", request, harness.Idempotent(), http.StatusOK)
	if got := releaseCount(s, operator); got != before {
		t.Errorf("unchanged export created %d releases", got-before)
	}
	templateAfter := s.Want(operator, "GET", templatePath, nil, nil, http.StatusOK)
	if templateAfter["etag"].(string) != templateBefore["etag"].(string) {
		t.Errorf("applying an unchanged template moved its ETag from %v to %v", templateBefore["etag"], templateAfter["etag"])
	}

	reexported := s.Want(operator, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)
	if reexported["digest"] != exported["digest"] {
		t.Errorf("applying an unchanged export moved the digest from %v to %v", exported["digest"], reexported["digest"])
	}
	replanned := s.Want(operator, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK)
	if !reflect.DeepEqual(replanned, planned) {
		t.Errorf("re-plan after apply differs:\nbefore %v\nafter  %v", planned, replanned)
	}

	s.Want(operator, "POST", "/api/v1/configuration/apply", map[string]any{"document": installationPolicyDocument(document)}, harness.Idempotent(), http.StatusOK)
	if got := releaseCount(s, operator); got != before+1 {
		t.Errorf("guardrail promotion created %d releases", got-before)
	}
	policies := items(s.Want(operator, "GET", "/api/v1/guardrail-policies", nil, nil, http.StatusOK)["items"])
	index := slices.IndexFunc(policies, func(p map[string]any) bool {
		return p["name"] == "installation-wide" && p["project_id"] == "installation"
	})
	if index < 0 {
		t.Fatalf("installation policy is not listed: %v", policies)
	}
	installed := policies[index]
	s.Want(operator, "POST", "/api/v1/guardrail-attachments", map[string]any{
		"scope": "installation", "scope_id": "installation", "policy_revision_id": installed["revision_id"], "order": 1,
	}, harness.Idempotent(), http.StatusCreated)
	testPromotionEmptyAttributionPolicyConverges(t, s, operator)
}

func testPromotionRejectsUnusableTemplateProviders(t *testing.T, s *service, operator *harness.Caller, exported map[string]any) {
	t.Helper()
	template := items(exported["templates"])[0]
	stale := maps.Clone(template)
	stale["name"] = "stale-provider"
	stale["provider_selector"] = "provider:" + uuid.NewString()
	wrongProject := maps.Clone(template)
	wrongProject["name"] = "wrong-provider-project"
	wrongProject["project"] = "Promotion-Second"
	document := maps.Clone(exported)
	document["templates"] = []map[string]any{stale, wrongProject}
	request := map[string]any{"document": document}
	want := []map[string]any{
		{"kind": "route_template", "key": "stale-provider", "action": "blocker", "detail": "provider_unknown"},
		{"kind": "route_template", "key": "wrong-provider-project", "action": "blocker", "detail": "provider_project_mismatch"},
	}
	plan := s.Want(operator, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK)
	if got := items(plan["blockers"]); !reflect.DeepEqual(got, want) {
		t.Errorf("template plan blockers = %v, want %v", got, want)
	}
	refused := s.Want(operator, "POST", "/api/v1/configuration/apply", request, harness.Idempotent(), http.StatusConflict)
	if got := items(refused["blockers"]); !reflect.DeepEqual(got, want) {
		t.Errorf("template apply blockers = %v, want %v", got, want)
	}
	after := s.Want(operator, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)["document"].(map[string]any)
	if !reflect.DeepEqual(after["templates"], exported["templates"]) {
		t.Fatalf("refused promotion changed the templates: %v", after["templates"])
	}
}

func installationPolicyDocument(exported map[string]any) map[string]any {
	guardrails, _ := exported["guardrails"].([]any)
	policies, _ := exported["guardrail_policies"].([]any)
	document := maps.Clone(exported)
	document["guardrails"] = slices.Concat([]any{map[string]any{
		"project": "", "name": "installation-keywords", "type": "builtin.keywords", "configuration": map[string]any{"words": []any{"forbidden"}},
	}}, guardrails)
	document["guardrail_policies"] = slices.Concat([]any{map[string]any{
		"project": "", "name": "installation-wide", "entries": []any{map[string]any{"guardrail": "installation-keywords", "phase": "input", "action": "block"}},
	}}, policies)
	return document
}

func (s *service) installationToken(owner *harness.Caller, name string) *harness.Caller {
	s.T.Helper()
	scopes := make([]string, 0, len(authz.TokenScopes()))
	for _, operation := range authz.TokenScopes() {
		scopes = append(scopes, operation.String())
	}
	token := s.Want(owner, "POST", "/api/v1/management-tokens", map[string]any{
		"name": name, "scopes": scopes, "expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
	}, harness.Idempotent(), http.StatusCreated)
	return &harness.Caller{Name: name + " token", Token: token["secret"].(string)}
}

func (s *service) seedPromotion(owner *harness.Caller, fixture canaryFixture) (*harness.Caller, string) {
	s.T.Helper()
	operator := s.installationToken(owner, "promotion")

	zone := s.Want(operator, "GET", "/api/v1/settings/budgets.time_zone", nil, nil, http.StatusOK)
	s.Want(operator, "PUT", "/api/v1/settings/budgets.time_zone", map[string]any{"value": "Europe/Berlin"}, harness.ETag(zone), http.StatusOK)
	budget := s.Want(operator, "GET", "/api/v1/budgets/installation", nil, nil, http.StatusOK)
	s.Want(operator, "PUT", "/api/v1/budgets/installation", map[string]any{"policy": map[string]any{"monthly_cost_limit": "500.00"}}, harness.ETag(budget), http.StatusOK)
	organization := fixture.ids["organization_id"]
	missingProjects := "/api/v1/organizations/" + uuid.NewString() + "/projects"
	s.Want(operator, "GET", missingProjects, nil, nil, http.StatusNotFound)
	s.Want(operator, "POST", missingProjects, map[string]any{"name": "Missing parent"}, harness.Idempotent(), http.StatusNotFound)
	second := s.Want(operator, "POST", "/api/v1/organizations/"+organization+"/projects", map[string]any{"name": "Promotion-Second"}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	template := s.Want(operator, "POST", "/api/v1/route-templates", map[string]any{
		"name": "promotion-template", "provider_selector": "provider:" + fixture.ids["provider_id"], "model_filter": "*",
		"slug_pattern": "templated-{model}", "overall_timeout_ms": 5000, "max_attempts": 1, "project_id": fixture.project,
	}, harness.Idempotent(), http.StatusCreated)
	price := func(model, input string) map[string]any {
		return map[string]any{"provider_kind": "openai_compatible", "provider_id": fixture.ids["provider_id"], "model": model, "operation": "generation", "currency": "USD", "input_per_million": input, "output_per_million": "2.00"}
	}
	s.Want(operator, "POST", "/api/v1/pricing/revisions", map[string]any{
		"effective_at": time.Now().UTC().Format(time.RFC3339), "prices": []any{price(vendor.Model, "1.00"), price("a-cheaper-model", "0.50")},
	}, harness.Idempotent(), http.StatusCreated)
	s.Want(operator, "POST", "/api/v1/pricing/discounts", map[string]any{"provider_kind": "openai_compatible", "provider_id": fixture.ids["provider_id"], "multiplier": "0.9"}, harness.Idempotent(), http.StatusCreated)
	card := s.Want(operator, "POST", "/api/v1/rate-cards", map[string]any{"owner": map[string]any{"kind": "organization", "id": organization}}, harness.Idempotent(), http.StatusCreated)
	s.Want(operator, "POST", "/api/v1/rate-cards/"+card["id"].(string)+"/revisions", map[string]any{"markup": "1.25"}, harness.Idempotent(), http.StatusCreated)
	group := func(name string, projects ...string) {
		grants := make([]any, 0, len(projects))
		for _, project := range projects {
			grants = append(grants, map[string]any{"value": project, "role": "viewer"})
		}
		s.Want(operator, "POST", "/scim/v2/Groups", map[string]any{
			"schemas":     []string{"urn:ietf:params:scim:schemas:core:2.0:Group"},
			"displayName": name,
			"urn:openllmproxy:params:scim:schemas:extension:2.0:Group": map[string]any{"role": "viewer", "accessScope": "assigned", "projects": grants},
		}, nil, http.StatusCreated)
	}
	bedrock := s.Want(operator, "POST", "/api/v1/providers", map[string]any{
		"name": "promotion-bedrock", "project_id": fixture.project,
		"configuration": map[string]any{"kind": "bedrock", "auth_mode": "default_chain", "profile_id": "bedrock-converse", "profile_revision": "1", "cloud_region": "us-east-1"},
	}, harness.Idempotent(), http.StatusCreated)
	s.Want(operator, "PUT", "/api/v1/providers/"+bedrock["id"].(string)+"/billing-import", map[string]any{
		"credential": map[string]any{"auth_mode": "workload"},
		"scope": map[string]any{
			"payer_account_id": "123456789012", "bucket": "olp-cur", "report_prefix": "cur/olp", "region": "us-east-1",
			"linked_account_ids": []string{"210987654321", "123456789012"},
		},
	}, harness.Idempotent(harness.ETag(bedrock)), http.StatusCreated)
	group("zeta", second, fixture.project)
	group("alpha", fixture.project)
	mfa := s.Want(operator, "GET", "/api/v1/settings/auth.mfa_required", nil, nil, http.StatusOK)
	s.Want(operator, "PUT", "/api/v1/settings/auth.mfa_required", map[string]any{"value": "true"}, harness.ETag(mfa), http.StatusOK)
	return operator, template["id"].(string)
}

func assertSettledPlan(t *testing.T, plan map[string]any) {
	t.Helper()
	for _, list := range []string{"conflicts", "blockers"} {
		if found := items(plan[list]); len(found) > 0 {
			t.Errorf("plan of an unchanged export has %s: %v", list, found)
		}
	}
	actions := items(plan["actions"])
	for _, action := range actions {
		if action["action"] != "noop" && action["action"] != "reuse" {
			t.Errorf("plan of an unchanged export wants %v %v %v", action["action"], action["kind"], action["key"])
		}
	}
	assertSorted(t, "actions", actions, func(a map[string]any) []string {
		return []string{text(a, "kind"), text(a, "key"), text(a, "action"), text(a, "detail")}
	})
}

func assertNormalizedDocument(t *testing.T, document map[string]any) {
	t.Helper()
	byName := func(entry map[string]any) []string {
		return []string{strings.ToLower(text(entry, "name")), text(entry, "name")}
	}
	byProjectName := func(entry map[string]any) []string {
		return []string{strings.ToLower(text(entry, "project")), strings.ToLower(text(entry, "name"))}
	}
	for _, list := range []string{"projects", "providers", "organizations"} {
		assertSorted(t, list, items(document[list]), byName)
	}
	assertSorted(t, "routes", items(document["routes"]), func(r map[string]any) []string { return []string{text(r, "slug")} })
	assertSorted(t, "templates", items(document["templates"]), func(r map[string]any) []string { return []string{text(r, "name")} })
	assertSorted(t, "guardrails", items(document["guardrails"]), byProjectName)
	assertSorted(t, "guardrail_policies", items(document["guardrail_policies"]), byProjectName)
	mappings := items(document["scim_group_mappings"])
	assertSorted(t, "scim_group_mappings", mappings, func(m map[string]any) []string { return []string{strings.ToLower(text(m, "name"))} })
	for _, mapping := range mappings {
		assertSorted(t, "scim_group_mappings "+text(mapping, "name")+" projects", items(mapping["projects"]), func(p map[string]any) []string {
			return []string{strings.ToLower(text(p, "project"))}
		})
	}
	pricing, _ := document["pricing"].(map[string]any)
	assertSorted(t, "pricing prices", items(pricing["prices"]), func(p map[string]any) []string {
		return []string{text(p, "provider_kind"), strings.ToLower(text(p, "provider")), strings.ToLower(text(p, "vendor_id")), text(p, "model"), text(p, "operation")}
	})
}

func assertExportedBillingImport(t *testing.T, document map[string]any) {
	t.Helper()
	providers := items(document["providers"])
	index := slices.IndexFunc(providers, func(p map[string]any) bool { return p["name"] == "promotion-bedrock" })
	if index < 0 {
		t.Fatalf("export has no promotion-bedrock provider: %v", providers)
	}
	billing, _ := providers[index]["billing_import"].(map[string]any)
	scope, _ := billing["scope"].(map[string]any)
	if scope["payer_account_id"] != "123456789012" {
		t.Errorf("exported promotion-bedrock billing import is %v", providers[index]["billing_import"])
	}
}

func assertSorted(t *testing.T, label string, entries []map[string]any, key func(map[string]any) []string) {
	t.Helper()
	if !slices.IsSortedFunc(entries, func(a, b map[string]any) int { return slices.Compare(key(a), key(b)) }) {
		t.Errorf("%s are not in sorted order: %v", label, entries)
	}
}

func items(value any) []map[string]any {
	list, _ := value.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		out = append(out, entry.(map[string]any))
	}
	return out
}

func text(entry map[string]any, field string) string {
	value, _ := entry[field].(string)
	return value
}

func testPromotionEmptyAttributionPolicyConverges(t *testing.T, s *service, owner *harness.Caller) {
	t.Helper()
	policies := map[string]map[string]any{
		uniqueName("empty-required"): {"required_attribution_keys": []any{}},
		uniqueName("empty-defaults"): {"attribution_defaults": map[string]any{}},
		uniqueName("empty-both"):     {"required_attribution_keys": []any{}, "attribution_defaults": map[string]any{}},
	}
	for name := range policies {
		s.Want(owner, "POST", "/api/v1/projects", map[string]any{"name": name}, harness.Idempotent(), http.StatusCreated)
	}
	exported := s.Want(owner, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)
	document := exported["document"].(map[string]any)
	for _, project := range items(document["projects"]) {
		if policy, ok := policies[text(project, "name")]; ok {
			project["attribution_policy"] = policy
		}
	}
	request := map[string]any{"document": document}
	s.Want(owner, "POST", "/api/v1/configuration/apply", request, harness.Idempotent(), http.StatusOK)
	assertSettledPlan(t, s.Want(owner, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK))
	for _, desired := range []any{map[string]any{"attribution_defaults": map[string]any{"team": "fixture"}}, nil} {
		for _, project := range items(document["projects"]) {
			if _, ok := policies[text(project, "name")]; ok {
				project["attribution_policy"] = desired
			}
		}
		plan := s.Want(owner, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK)
		actions := items(plan["actions"])
		for name := range policies {
			index := slices.IndexFunc(actions, func(action map[string]any) bool {
				return action["kind"] == "project" && action["key"] == name
			})
			if index < 0 || actions[index]["action"] != "replace" {
				t.Fatalf("changed attribution policy for %s was suppressed: %v", name, actions)
			}
		}
		s.Want(owner, "POST", "/api/v1/configuration/apply", request, harness.Idempotent(), http.StatusOK)
		assertSettledPlan(t, s.Want(owner, "POST", "/api/v1/configuration/plan", request, nil, http.StatusOK))
	}
}

func testPromotionCLIReview(t *testing.T, s *service, operator *harness.Caller, document map[string]any) {
	t.Helper()
	directory := t.TempDir()
	documentPath, tokenPath := filepath.Join(directory, "configuration.json"), filepath.Join(directory, "token")
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(documentPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(tokenPath, []byte(operator.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, comment, review := filepath.Join(directory, "plan.json"), filepath.Join(directory, "comment.json"), filepath.Join(directory, "review.json")
	command := exec.CommandContext(t.Context(), harness.Required(t, "OLP_TEST_BINARY"), "config", "plan", "--file", documentPath, "--output", plan)
	command.Env = s.Env.List(map[string]string{"OLP_MANAGEMENT_URL": s.Origin, "OLP_MANAGEMENT_TOKEN_FILE": tokenPath})
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("plan configuration: %v\n%s", err, output)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{{filepath.Join(root, "scripts/promotion-comment.mjs"), plan, comment, review}, {filepath.Join(root, "scripts/verify-promotion-review.mjs"), plan, review}} {
		command := exec.CommandContext(t.Context(), "node", arguments...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("review current CLI plan: %v\n%s", err, output)
		}
	}
}

func testPromotionPolicyMembers(t *testing.T, s *service, operator *harness.Caller, document map[string]any) {
	t.Helper()
	for _, section := range []string{"routes", "templates"} {
		for _, tc := range []struct {
			policy string
			valid  bool
		}{
			{`{"constraints":{"max_cost":"1.00"},"defaults":{"allow_fallbacks":false}}`, true},
			{`{"constraints":null,"defaults":null}`, true},
			{`{"constraints":{"max_cost":null},"defaults":{"strategy":null}}`, true},
			{`{"constraints":{"max_costt":"1.00"}}`, false},
			{`{"constraints":{"Require_zero_data_retention":true}}`, false},
			{`{"defaults":{"allow_fallbackss":false}}`, false},
			{`{"defaults":{"strategy":"weighted","Strategy":"price"}}`, false},
		} {
			encoded, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			var changed map[string]any
			if err := json.Unmarshal(encoded, &changed); err != nil {
				t.Fatal(err)
			}
			entries := items(changed[section])
			if len(entries) == 0 {
				t.Fatalf("no %s fixture", section)
			}
			entries[0]["routing_policy"] = json.RawMessage(tc.policy)
			if tc.valid {
				s.Want(operator, "POST", "/api/v1/configuration/plan", map[string]any{"document": changed}, nil, http.StatusOK)
				continue
			}
			for _, operation := range []string{"plan", "apply"} {
				response := s.Want(operator, "POST", "/api/v1/configuration/"+operation, map[string]any{"document": changed}, harness.Idempotent(), http.StatusBadRequest)
				if response["type"] != "https://openllmproxy.dev/problems/invalid_json" {
					t.Fatalf("%s %s: %v", section, operation, response)
				}
			}
		}
	}
}

func TestARefusedConfigurationApplyIsNotReplayedOnceItsConflictIsResolved(t *testing.T) {
	t.Parallel()
	s := startService(t)
	operator := s.installationToken(s.Owner(), "promotion-retry")
	exported := s.Want(operator, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)
	request := map[string]any{"document": exported["document"], "expected_digest": exported["digest"]}

	const setting = "/api/v1/settings/auth.mfa_required"
	original := s.Want(operator, "GET", setting, nil, nil, http.StatusOK)
	drifted := s.Want(operator, "PUT", setting, map[string]any{"value": "true"}, harness.ETag(original), http.StatusOK)
	apply := harness.Idempotent()
	refused := s.Want(operator, "POST", "/api/v1/configuration/apply", request, apply, http.StatusConflict)
	if conflicts := items(refused["conflicts"]); len(conflicts) != 1 || conflicts[0]["detail"] != "configuration_changed" {
		t.Fatalf("apply over a drifted destination = %v, want one configuration_changed conflict", refused)
	}

	s.Want(operator, "PUT", setting, map[string]any{"value": original["value"]}, harness.ETag(drifted), http.StatusOK)
	s.Want(operator, "POST", "/api/v1/configuration/apply", request, apply, http.StatusOK)
}

func TestPromotionReturnsThePlanBeforeCertifyingMCP(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	const project, name = "mcp-promotion", "reviewed-server"
	s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": project}, harness.Idempotent(), http.StatusCreated)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer upstream.Close()
	ref := fmt.Sprintf("mcp/%x", sha256.Sum256([]byte(promotion.TupleKey(project, name))))
	request := func(server map[string]any) map[string]any {
		return map[string]any{"document": map[string]any{
			"api_version": "openllmproxy.dev/config/v2", "mcp_servers": []map[string]any{server},
		}}
	}
	server := map[string]any{
		"project": project, "name": name, "transport": "streamable_http",
		"endpoint": upstream.URL + "/mcp", "enabled": true, "catalog_digest": strings.Repeat("0", 64),
	}
	blockedServer := maps.Clone(server)
	blockedServer["credential_ref"] = ref
	blocked := request(blockedServer)
	plan := s.Want(owner, "POST", "/api/v1/configuration/plan", blocked, nil, http.StatusOK)
	if got := items(plan["blockers"]); len(got) != 1 {
		t.Fatalf("missing a destination binding should block the plan, got %v", plan)
	}
	refused := s.Want(owner, "POST", "/api/v1/configuration/apply", blocked, harness.Idempotent(), http.StatusConflict)
	if !reflect.DeepEqual(refused["blockers"], plan["blockers"]) || !reflect.DeepEqual(refused["actions"], plan["actions"]) {
		t.Errorf("apply returned a different plan, got %v, expected %v", refused, plan)
	}

	drifted := request(server)
	drifted["expected_digest"] = strings.Repeat("0", 64)
	refused = s.Want(owner, "POST", "/api/v1/configuration/apply", drifted, harness.Idempotent(), http.StatusConflict)
	if conflicts := items(refused["conflicts"]); len(conflicts) != 1 || conflicts[0]["detail"] != "configuration_changed" {
		t.Errorf("stale destination digest returned %v", refused)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("nonapplicable promotion contacted the MCP server %d times", got)
	}
}

func TestPromotionVerifiesThePublishedAgentCard(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	const project, name, secret = "agent-promotion", "card-check", "fixture-agent-token"
	s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": project}, harness.Idempotent(), http.StatusCreated)
	profile := s.Want(owner, "GET", "/api/v1/profile", nil, nil, http.StatusOK)
	pricing := uuid.NewString()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO olp.pricing_revisions(id,revision,effective_at,created_by)
		SELECT $1,coalesce(max(revision),0)+1,now(),$2 FROM olp.pricing_revisions`, pricing, profile["id"]); err != nil {
		t.Fatal(err)
	}
	card := func(endpoint string) string {
		return sameJSON(t, a2a.AgentCard{SupportedInterfaces: []*a2a.AgentInterface{
			{URL: endpoint, ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version},
		}})
	}
	var requests atomic.Int32
	var unavailable, concurrentChange atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/agent-card.json" || r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		requests.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if concurrentChange.Load() {
			if _, err := s.Pool.Exec(r.Context(), `UPDATE olp.agent_publications
				SET draft=jsonb_set(draft,'{agent,max_cost}','"3"'),etag=uuidv7() WHERE name=$1`, name); err != nil {
				t.Errorf("change destination draft during card verification: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		_, _ = fmt.Fprint(w, card("http://"+r.Host+"/rpc"))
	}))
	defer upstream.Close()
	ref := fmt.Sprintf("agent/%x", sha256.Sum256([]byte(promotion.TupleKey(project, "agent", name))))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(card(upstream.URL+"/rpc"))))
	request := func(endpoint, cost string, bindings map[string]string, projects ...map[string]string) map[string]any {
		draft := map[string]any{"name": name, "agent": map[string]any{
			"protocol": "a2a-1.0.0", "endpoint": endpoint, "card_digest": digest,
			"pricing_revision_id": pricing, "max_cost": cost,
		}}
		return map[string]any{
			"document": map[string]any{"api_version": "openllmproxy.dev/config/v2", "projects": projects, "agent_publications": []map[string]any{
				{"project": project, "kind": "agent", "draft": draft, "published": draft, "credential_ref": ref, "published_credential_ref": ref},
			}},
			"secret_bindings": bindings,
		}
	}
	const applyPath = "/api/v1/configuration/apply"
	refused := s.Want(owner, "POST", applyPath, request(upstream.URL+"/unlisted", "1", map[string]string{ref: secret}), harness.Idempotent(), http.StatusUnprocessableEntity)
	if !strings.Contains(text(refused, "detail"), "pinned agent card") {
		t.Errorf("promotion with an invalid agent interface returned %v", refused)
	}
	agents := s.Want(owner, "GET", "/api/v1/agents", nil, nil, http.StatusOK)
	if got := items(agents["items"]); len(got) != 0 {
		t.Fatalf("invalid card left an agent behind: %v", got)
	}
	initial := request(upstream.URL+"/rpc", "1", map[string]string{ref: secret})
	initial["document"].(map[string]any)["pricing"] = map[string]any{
		"effective_at": time.Now().UTC().Format(time.RFC3339),
		"prices":       []any{map[string]any{"provider_kind": "openai_compatible", "model": vendor.Model, "operation": "generation", "currency": "USD", "input_per_million": "1", "output_per_million": "2"}},
	}
	before := releaseCount(s, owner)
	s.Want(owner, "POST", applyPath, initial, harness.Idempotent(), http.StatusOK)
	if got := releaseCount(s, owner); got != before+1 {
		t.Errorf("agent and pricing changes created %d releases", got-before)
	}
	created := items(s.Want(owner, "GET", "/api/v1/agents", nil, nil, http.StatusOK)["items"])
	if len(created) != 1 || text(created[0], "revision_id") == "" {
		t.Fatalf("expected an agent with a selected revision, got %v", created)
	}
	unavailable.Store(true)
	s.Want(owner, "POST", applyPath, request(upstream.URL+"/rpc", "1", nil, map[string]string{"name": "unrelated-project"}), harness.Idempotent(), http.StatusOK)
	if got := releaseCount(s, owner); got != before+1 {
		t.Errorf("reapplying the same agent changed the runtime release count to %d", got)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("reapplying the selected revision sent %d total card requests, want 2", got)
	}
	projectList := items(s.Want(owner, "GET", "/api/v1/projects", nil, nil, http.StatusOK)["items"])
	if !slices.ContainsFunc(projectList, func(project map[string]any) bool { return project["name"] == "unrelated-project" }) {
		t.Fatalf("the card outage blocked the unrelated project: %v", projectList)
	}
	unavailable.Store(false)

	concurrentChange.Store(true)
	update := request(upstream.URL+"/rpc", "2", nil)
	idempotency := harness.Idempotent()
	conflict := s.Want(owner, "POST", applyPath, update, idempotency, http.StatusConflict)
	conflicts := items(conflict["conflicts"])
	if len(conflicts) != 1 || conflicts[0]["detail"] != "agent_publication_changed" || text(conflict, "digest") == "" || len(items(conflict["actions"])) == 0 {
		t.Errorf("a concurrent change must return the full conflict plan, got %v", conflict)
	}
	agentPath := "/api/v1/agents/" + text(created[0], "id")
	current := s.Want(owner, "GET", agentPath, nil, nil, http.StatusOK)
	if current["revision_id"] != created[0]["revision_id"] || !strings.Contains(sameJSON(t, current["draft"]), `"max_cost":"3"`) {
		t.Fatalf("rejected promotion overwrote the concurrent change or selected a revision: %v", current)
	}
	concurrentChange.Store(false)
	s.Want(owner, "POST", applyPath, update, idempotency, http.StatusOK)
	if got := requests.Load(); got != 4 {
		t.Errorf("changed definitions sent %d total card requests, want 4", got)
	}

	ready := s.Want(owner, "GET", agentPath, nil, nil, http.StatusOK)
	publish := harness.Idempotent(harness.ETag(ready))
	published := s.Want(owner, "POST", agentPath+"/publish", nil, publish, http.StatusOK)
	calls, releases := requests.Load(), releaseCount(s, owner)
	unavailable.Store(true)
	replayed := s.Want(owner, "POST", agentPath+"/publish", nil, publish, http.StatusOK)
	if !reflect.DeepEqual(replayed, published) || requests.Load() != calls || releaseCount(s, owner) != releases {
		t.Fatal("retrying an agent publication changed the reply, fetched the card or published again")
	}
}

func TestPromotionAppliesOrganizationGuardrailsToExistingProject(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	create := func(path string, body map[string]any) map[string]any {
		t.Helper()
		return s.Want(owner, "POST", "/api/v1/"+path, body, harness.Idempotent(), http.StatusCreated)
	}
	org := create("organizations", map[string]any{"name": "group"})
	controls := create("organizations/"+text(org, "id")+"/projects", map[string]any{"name": "controls"})
	project := text(create("projects", map[string]any{"name": "serving"}), "id")
	provider := s.activeProvider(owner, "provider", newVendor(t).URL, project)
	slug := uniqueName("guarded")
	s.publishedRoute(owner, slug, provider, project)
	key := create("api-keys", map[string]any{"name": "inference", "scopes": []string{"inference"}, "project_id": project})
	caller := &harness.Caller{Name: "inference", Token: text(key, "secret")}
	definition := create("guardrails", map[string]any{
		"name": "keywords", "type": "builtin.keywords", "project_id": controls["id"], "configuration": map[string]any{"words": []string{"forbidden"}},
	})
	s.Want(owner, "POST", "/api/v1/guardrails/"+text(definition, "id")+"/activate", map[string]any{"revision_id": definition["revision_id"]}, harness.Idempotent(harness.ETag(definition)), http.StatusNoContent)
	entry := map[string]any{"guardrail_id": definition["id"], "revision_id": definition["revision_id"], "phase": "input", "action": "block"}
	policy := create("guardrail-policies", map[string]any{"name": "policy", "project_id": controls["id"], "entries": []any{entry}})
	s.Want(owner, "POST", "/api/v1/guardrail-policies/"+text(policy, "policy_id")+"/activate", map[string]any{"revision_id": policy["revision_id"]}, harness.Idempotent(harness.ETag(policy)), http.StatusNoContent)
	create("guardrail-attachments", map[string]any{"scope": "organization", "scope_id": org["id"], "policy_revision_id": policy["revision_id"], "order": 0})
	request := map[string]any{"model": slug, "messages": []any{map[string]any{"role": "user", "content": "forbidden"}}}
	s.Eventually("unassigned project", 15*time.Second, func() (bool, string) {
		status, raw := s.Do(caller, "POST", "/v1/chat/completions", request, nil)
		return status == http.StatusOK, describe(status, raw)
	})
	assign := map[string]any{"document": map[string]any{"api_version": "openllmproxy.dev/config/v2", "projects": []map[string]string{{"name": "serving", "organization": "group"}}}}
	before := releaseCount(s, owner)
	for range 2 {
		s.Want(owner, "POST", "/api/v1/configuration/apply", assign, harness.Idempotent(), http.StatusOK)
		if got := releaseCount(s, owner); got != before+1 {
			t.Fatalf("project assignment and repeat created %d releases, want one", got-before)
		}
	}
	s.Eventually("organization guardrail", 15*time.Second, func() (bool, string) {
		status, raw := s.Do(caller, "POST", "/v1/chat/completions", request, nil)
		return status == http.StatusBadRequest && strings.Contains(string(raw), "guardrail_blocked"), describe(status, raw)
	})
}

func TestPromotionPreservesDraftEditsMadeAfterReview(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	projectID := text(s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "promotion"}, harness.Idempotent(), http.StatusCreated), "id")
	provider := s.activeProvider(owner, "provider", newVendor(t).URL, projectID)
	slug := uniqueName("review")
	s.publishedRoute(owner, slug, provider, projectID)
	operator := s.installationToken(owner, "promotion")
	review := func() map[string]any {
		exported := s.Want(operator, "GET", "/api/v1/configuration/export", nil, nil, http.StatusOK)
		input := map[string]any{"document": exported["document"], "expected_digest": exported["digest"]}
		plan := s.Want(operator, "POST", "/api/v1/configuration/plan", input, nil, http.StatusOK)
		if conflicts := items(plan["conflicts"]); len(conflicts) != 0 {
			t.Fatalf("fresh plan has conflicts: %v", conflicts)
		}
		return input
	}
	old := review()
	edit := map[string]any{
		"slug": slug, "project_id": projectID, "operations": []string{"generation"}, "overall_timeout_ms": 15000, "max_attempts": 1,
		"fidelity": map[string]any{"mode": "transformed"},
		"targets":  []any{map[string]any{"provider_id": provider["id"], "provider_model": vendor.Model, "priority": 0, "weight": 1, "timeout_ms": 2000}},
	}
	draft := s.Want(owner, "POST", "/api/v1/route-drafts", edit, harness.Idempotent(), http.StatusCreated)
	draftPath := "/api/v1/route-drafts/" + text(draft, "id")
	checkRefused := func(input map[string]any, expectedTimeout float64) {
		t.Helper()
		reply := s.Want(operator, "POST", "/api/v1/configuration/apply", input, harness.Idempotent(), http.StatusConflict)
		if conflicts := items(reply["conflicts"]); len(conflicts) != 1 || conflicts[0]["detail"] != "configuration_changed" {
			t.Fatalf("apply after draft changed: %v", reply)
		}
		if got := s.Want(owner, "GET", draftPath, nil, nil, http.StatusOK)["overall_timeout_ms"]; got != expectedTimeout {
			t.Fatalf("draft timeout = %v, want %v", got, expectedTimeout)
		}
	}
	checkRefused(old, 15000)
	updated := review()
	edit["overall_timeout_ms"] = 20000
	s.Want(owner, "PUT", draftPath, edit, harness.ETag(draft), http.StatusOK)
	checkRefused(updated, 20000)
	s.Want(operator, "POST", "/api/v1/configuration/apply", review(), harness.Idempotent(), http.StatusOK)
	if got := s.Want(owner, "GET", draftPath, nil, nil, http.StatusOK)["overall_timeout_ms"]; got != 5000.0 {
		t.Fatalf("freshly reviewed apply staged timeout %v, want 5000", got)
	}
}
