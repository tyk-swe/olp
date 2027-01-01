//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/tests/harness"
)

// readinessRoute reports 503 by design until a process has a fresh snapshot.
const readinessRoute = "GET /api/v1/health/ready"

var routeParameter = regexp.MustCompile(`\{[^}]+\}`)

func sweepPath(pattern string, known map[string]string) string {
	_, path, _ := strings.Cut(pattern, " ")
	resolved := routeParameter.ReplaceAllStringFunc(path, func(parameter string) string {
		name := strings.Trim(parameter, "{}")
		if value, ok := known[name]; ok {
			return value
		}
		switch name {
		case "scope":
			return "route-draft"
		case "key":
			return "sweep.unknown"
		case "source", "external_id":
			return "sweep"
		case "provider_kind":
			return "openai_compatible"
		case "plugin_digest", "end_user_digest":
			return strings.Repeat("0", 64)
		case "trace_id":
			return strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		return uuid.NewString()
	})
	now := time.Now().UTC()
	switch {
	case path == "/api/v1/usage/comparison":
		end := now.Truncate(24 * time.Hour)
		return resolved + "?" + url.Values{
			"start":      {end.AddDate(0, 0, -1).Format(time.RFC3339)},
			"end":        {end.Format(time.RFC3339)},
			"project_id": {known["project_id"]},
		}.Encode()
	case path == "/api/v1/usage/reconciliation", strings.HasSuffix(path, "/invoiced-costs"):
		return resolved + "?" + url.Values{
			"start": {now.Add(-24 * time.Hour).Format(time.DateOnly)},
			"end":   {now.Format(time.DateOnly)},
		}.Encode()
	case path == "/api/v1/mcp-tool-calls/analytics":
		return resolved + "?" + url.Values{
			"start": {now.Add(-time.Hour).Format(time.RFC3339)},
			"end":   {now.Format(time.RFC3339)},
		}.Encode()
	case path == "/api/v1/mcp-tool-calls/analytics/breakdown":
		return resolved + "?" + url.Values{
			"start":     {now.Add(-time.Hour).Format(time.RFC3339)},
			"end":       {now.Format(time.RFC3339)},
			"dimension": {"server"},
		}.Encode()
	case path == "/api/v1/usage/guardrails/breakdown":
		return resolved + "?" + url.Values{
			"start":     {now.Add(-time.Hour).Format(time.RFC3339)},
			"end":       {now.Format(time.RFC3339)},
			"dimension": {"guardrail_id"},
		}.Encode()
	case strings.HasPrefix(path, "/api/v1/usage/"):
		return resolved + "?" + url.Values{
			"start":     {now.Add(-time.Hour).Format(time.RFC3339)},
			"end":       {now.Format(time.RFC3339)},
			"dimension": {"route"},
		}.Encode()
	case strings.HasSuffix(path, "/revisions/diff"):
		return resolved + "?" + url.Values{"from": {uuid.NewString()}, "to": {uuid.NewString()}}.Encode()
	case path == "/api/v1/evals/runs/{run_id}/diff":
		return resolved + "?" + url.Values{"compare_to": {uuid.NewString()}}.Encode()
	case path == "/api/v1/media-jobs/{job_id}/content":
		return resolved + "?variant=video"
	case path == "/api/v1/batch-jobs/{job_id}/preview", path == "/api/v1/batch-jobs/{job_id}/content":
		return resolved + "?stream=output"
	case path == "/api/v1/code/routes/{id}/client-config":
		return resolved + "?" + url.Values{"gateway_url": {"https://gateway.example.com"}}.Encode()
	case path == "/api/v1/delegation-options":
		return resolved + "?" + url.Values{"api_key_id": {known["api_key_id"]}}.Encode()
	case path == "/api/v1/guardrails/preview":
		return resolved + "?" + url.Values{
			"route_id":   {known["route_id"]},
			"api_key_id": {known["api_key_id"]},
			"operation":  {"generation"},
			"surface":    {"openai-chat"},
			"mode":       {"unary"},
		}.Encode()
	default:
		return resolved
	}
}

type canaryFixture struct {
	ids     map[string]string
	project string
}

// seedCanary creates a project whose resource names contain "canary", so any
// response mentioning that word has crossed a project boundary.
func (s *service) seedCanary(owner *harness.Caller, vendorURL string) canaryFixture {
	s.T.Helper()
	organization := s.Want(owner, "POST", "/api/v1/organizations", map[string]any{"name": "canary-organization"}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	project := s.Want(owner, "POST", "/api/v1/organizations/"+organization+"/projects", map[string]any{"name": "canary-project"}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	provider := s.activeProvider(owner, "canary-provider", vendorURL, project)
	draft, activated := s.publishedRoute(owner, "canary-route", provider, project)
	key := s.Want(owner, "POST", "/api/v1/api-keys", map[string]any{"allow_all_routes": true, "name": "canary-key", "scopes": []string{"inference"}, "project_id": project}, harness.Idempotent(), http.StatusCreated)
	group := s.Want(owner, "POST", "/api/v1/budget-groups", map[string]any{"name": "canary-budget", "monthly_cost_limit": "5.00", "project_id": project}, harness.Idempotent(), http.StatusCreated)
	increase := s.Want(owner, "POST", "/api/v1/budget-increases", map[string]any{"target": map[string]any{"kind": "budget_group", "id": group["id"]}, "window": "month", "amount": "1", "reason": "canary increase"}, harness.Idempotent(), http.StatusCreated)
	policy := s.Want(owner, "POST", "/api/v1/guardrail-policies", map[string]any{"name": "canary-policy", "project_id": project, "entries": []any{}}, harness.Idempotent(), http.StatusCreated)
	s.Want(owner, "POST", "/api/v1/guardrail-policies/"+policy["policy_id"].(string)+"/activate", map[string]any{"revision_id": policy["revision_id"]}, harness.Idempotent(harness.ETag(policy)), http.StatusNoContent)
	attachment := s.Want(owner, "POST", "/api/v1/guardrail-attachments", map[string]any{"scope": "installation", "scope_id": "installation", "policy_revision_id": policy["revision_id"], "order": 0}, harness.Idempotent(), http.StatusCreated)
	routeID, ok := activated["route_id"].(string)
	if !ok {
		s.T.Fatalf("activated route missing string route_id: %v", activated)
	}
	keyID, ok := key["id"].(string)
	if !ok {
		s.T.Fatalf("canary key missing string id: %v", key)
	}
	preview := "/api/v1/guardrails/preview?" + url.Values{
		"route_id":   {routeID},
		"api_key_id": {keyID},
		"operation":  {"generation"},
		"surface":    {"openai-chat"},
		"mode":       {"unary"},
	}.Encode()
	s.Eventually("the canary runtime snapshot being ready", harness.StartupLimit, func() (bool, string) {
		status, raw := s.Do(owner, "GET", preview, nil, nil)
		return status == http.StatusOK, describe(status, raw)
	})
	return canaryFixture{
		project: project,
		ids: map[string]string{
			"organization_id": organization,
			"project_id":      project,
			"provider_id":     provider["id"].(string),
			"draft_id":        draft["id"].(string),
			"route_id":        activated["route_id"].(string),
			"api_key_id":      key["id"].(string),
			"budget_group_id": group["id"].(string),
			"increase_id":     increase["id"].(string),
			"policy_id":       policy["policy_id"].(string),
			"revision_id":     policy["revision_id"].(string),
			"attachment_id":   attachment["id"].(string),
		},
	}
}

func (f canaryFixture) named(path string) bool {
	for _, id := range f.ids {
		if strings.Contains(path, id) {
			return true
		}
	}
	return false
}

func secureReads(t *testing.T) []string {
	t.Helper()
	requirements, err := access.ContractRequirements()
	if err != nil {
		t.Fatal(err)
	}
	patterns := make([]string, 0, len(requirements))
	for pattern, requirement := range requirements {
		if !requirement.Public && strings.HasPrefix(pattern, "GET ") {
			patterns = append(patterns, pattern)
		}
	}
	sort.Strings(patterns)
	return patterns
}

// TestManagementReadsAnswerWithoutServerErrors reads every secured management
// route against seeded data. A query that no longer matches the schema answers
// 5xx here, because nothing else runs this SQL before merge.
func TestManagementReadsAnswerWithoutServerErrors(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	fixture := s.seedCanary(owner, newVendor(t).URL)
	for _, pattern := range secureReads(t) {
		status, raw := s.Do(owner, "GET", sweepPath(pattern, fixture.ids), nil, nil)
		if pattern == readinessRoute && status == http.StatusServiceUnavailable {
			continue
		}
		switch pattern {
		case "GET /api/v1/code/plugin-registry":
			// The pinned registry is fetched from GitHub. Validate both
			// documented outcomes without depending on external availability.
			var registry struct {
				Packages []string
				Items    []json.RawMessage
				Type     string
				Status   int
			}
			if json.Unmarshal(raw, &registry) == nil {
				if status == http.StatusOK && registry.Packages != nil && registry.Items != nil && len(registry.Packages) == len(registry.Items) {
					continue
				}
				if status == http.StatusServiceUnavailable && registry.Status == status && registry.Type == "https://openllmproxy.dev/problems/registry_unavailable" {
					continue
				}
			}
			t.Errorf("%s: %s", pattern, describe(status, raw))
			continue
		case "GET /api/v1/code/attempts", "GET /api/v1/code/decisions", "GET /api/v1/code/refusals", "GET /api/v1/code/token-windows":
			if status != http.StatusOK {
				t.Errorf("%s: %s", pattern, describe(status, raw))
				continue
			}
		}
		if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity || status >= http.StatusInternalServerError {
			t.Errorf("%s: %s", pattern, describe(status, raw))
		}
	}
}

// TestManagementIsolationSweep reads every secured management route as an
// assigned member and a project-scoped token of another project. No response
// may mention the canary, and naming a canary resource must answer as if it
// did not exist.
func TestManagementIsolationSweep(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	fixture := s.seedCanary(owner, newVendor(t).URL)
	project := s.Want(owner, "POST", "/api/v1/projects", map[string]any{"name": "isolated"}, harness.Idempotent(), http.StatusCreated)

	member, userID := s.assignProjectMember(owner, "isolated-operator@example.com", authz.RoleOperator, project["id"].(string), "manager")

	scopes := make([]string, 0, len(authz.TokenScopes()))
	for _, operation := range authz.TokenScopes() {
		scopes = append(scopes, operation.String())
	}
	token := s.Want(owner, "POST", "/api/v1/management-tokens", map[string]any{
		"name": "isolated", "scopes": scopes, "project_ids": []string{project["id"].(string)},
		"expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
	}, harness.Idempotent(), http.StatusCreated)

	callers := []*harness.Caller{
		member,
		{Name: "project token", Token: token["secret"].(string)},
	}
	for _, pattern := range secureReads(t) {
		path := sweepPath(pattern, fixture.ids)
		for _, c := range callers {
			status, raw := s.Do(c, "GET", path, nil, nil)
			if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
				t.Errorf("%s as %s: %s", pattern, c.Name, describe(status, raw))
			}
			if strings.Contains(string(raw), "canary") || strings.Contains(string(raw), fixture.ids["attachment_id"]) {
				t.Errorf("%s as %s disclosed another project (%d)", pattern, c.Name, status)
			}
			if fixture.named(path) && status/100 == 2 {
				t.Errorf("%s as %s: %s for another project's resource", pattern, c.Name, describe(status, raw))
			}
		}
	}

	t.Run("project_policy_promotion_preserves_local_state_and_rolls_back", func(t *testing.T) {
		sub := s.withT(t)
		other := sub.Want(owner, "POST", "/api/v1/projects", map[string]any{"name": "batch-policy"}, harness.Idempotent(), http.StatusCreated)
		projectID, otherID := project["id"].(string), other["id"].(string)
		path := "/api/v1/projects/" + projectID
		templates := sub.Want(owner, "GET", path+"/limit-templates", nil, nil, http.StatusOK)
		sub.Want(owner, "PUT", path+"/limit-templates", map[string]any{
			"templates": map[string]any{"retained": map[string]any{"requests_per_minute": 5}},
		}, harness.ETag(templates), http.StatusOK)
		sub.Want(owner, "POST", "/api/v1/api-keys", map[string]any{
			"allow_all_routes": true, "name": "template-member", "scopes": []string{"inference"}, "project_id": projectID, "limit_template": "retained",
		}, harness.Idempotent(), http.StatusCreated)
		for index, id := range []string{projectID, otherID} {
			policyPath := "/api/v1/projects/" + id + "/end-user-policy"
			current := sub.Want(owner, "GET", policyPath, nil, nil, http.StatusOK)
			sub.Want(owner, "PUT", policyPath, map[string]any{"policy": map[string]any{
				"defaults":  map[string]any{"requests_per_minute": 11 - index},
				"overrides": map[string]any{strings.Repeat("a", 64): map[string]any{"requests_per_minute": 3}},
				"blocked":   []string{strings.Repeat("b", 64)},
			}}, harness.ETag(current), http.StatusOK)
		}
		live := sub.Want(owner, "GET", path+"/end-user-policy", nil, nil, http.StatusOK)
		document := map[string]any{"api_version": "openllmproxy.dev/config/v2", "projects": []map[string]any{
			{"name": project["name"], "end_user_defaults": map[string]any{"requests_per_minute": 11}},
			{"name": other["name"], "end_user_defaults": map[string]any{"requests_per_minute": 11}},
		}}
		sub.Want(owner, "POST", "/api/v1/configuration/apply", map[string]any{"document": document}, harness.Idempotent(), http.StatusOK)
		liveAfter := sub.Want(owner, "GET", path+"/end-user-policy", nil, nil, http.StatusOK)
		promoted := sub.Want(owner, "GET", "/api/v1/projects/"+otherID+"/end-user-policy", nil, nil, http.StatusOK)
		livePolicy := sameJSON(t, live["policy"])
		promotedPolicy := sameJSON(t, promoted["policy"])
		if livePolicy != promotedPolicy {
			t.Fatalf("promoted policy = %s, live policy = %s", promotedPolicy, livePolicy)
		}
		invalid := map[string]any{"api_version": "openllmproxy.dev/config/v2", "projects": []map[string]any{
			{"name": other["name"], "end_user_defaults": map[string]any{"requests_per_minute": 17}},
			{"name": project["name"], "end_user_defaults": map[string]any{"requests_per_minute": 17}, "limit_templates": map[string]any{}},
		}}
		problem := sub.Want(owner, "POST", "/api/v1/configuration/apply", map[string]any{"document": invalid}, harness.Idempotent(), http.StatusConflict)
		if problem["type"] != "https://openllmproxy.dev/problems/template_in_use" {
			t.Fatalf("promotion did not reach the referenced-template check: %v", problem)
		}
		for index, id := range []string{projectID, otherID} {
			current := sub.Want(owner, "GET", "/api/v1/projects/"+id+"/end-user-policy", nil, nil, http.StatusOK)
			currentPolicy := sameJSON(t, current["policy"])
			before := []map[string]any{liveAfter, promoted}[index]
			if currentPolicy != livePolicy || current["etag"] != before["etag"] {
				t.Fatalf("failed promotion changed project %s policy or version: %v", id, current)
			}
		}
	})

	t.Run("queued_mutation_rechecks_project_membership", func(t *testing.T) {
		sub := s.withT(t)
		projectID := project["id"].(string)
		path := "/api/v1/projects/" + projectID + "/end-user-policy"
		current := sub.Want(callers[0], "GET", path, nil, nil, http.StatusOK)
		gate, err := sub.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = gate.Rollback(t.Context()) }()
		var gatePID int32
		if err := gate.QueryRow(t.Context(), "SELECT pg_backend_pid() FROM olp.projects WHERE id=$1 FOR UPDATE", projectID).Scan(&gatePID); err != nil {
			t.Fatal(err)
		}
		type response struct {
			status int
			raw    []byte
			err    error
		}
		result := make(chan response, 1)
		go func() {
			status, raw, err := sub.TryDo(callers[0], "PUT", path, map[string]any{"policy": nil}, harness.ETag(current))
			result <- response{status, raw, err}
		}()
		sub.Eventually("the policy mutation waiting for the concurrent membership change", 5*time.Second, func() (bool, string) {
			var blocked bool
			err := sub.Pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))", gatePID).Scan(&blocked)
			if err != nil {
				t.Fatal(err)
			}
			return blocked, "the mutation has not reached the membership transaction"
		})
		if _, err := gate.Exec(t.Context(), "DELETE FROM olp.project_members WHERE project_id=$1 AND user_id=$2", projectID, userID); err != nil {
			t.Fatal(err)
		}
		if err := gate.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case reply := <-result:
			if reply.err != nil {
				t.Fatal(reply.err)
			}
			if reply.status != http.StatusNotFound {
				t.Fatalf("queued mutation retained revoked project authority: %s", describe(reply.status, reply.raw))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("queued mutation did not finish after the membership change")
		}
		after := sub.Want(owner, "GET", path, nil, nil, http.StatusOK)
		if beforeJSON, afterJSON := sameJSON(t, current), sameJSON(t, after); beforeJSON != afterJSON {
			t.Fatalf("denied mutation changed the project policy: before %s, after %s", beforeJSON, afterJSON)
		}
	})
	t.Run("guardrail_journey", func(t *testing.T) {
		testGuardrailJourney(t, s, owner)
	})
	t.Run("promotion_round_trip", func(t *testing.T) {
		testPromotionRoundTrip(t, s, owner, fixture)
	})
}
