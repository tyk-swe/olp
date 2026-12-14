//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/tests/harness"
)

func testGuardrailJourney(t *testing.T, parent *service, owner *harness.Caller) {
	s := parent.withT(t)
	project := s.Want(owner, "POST", "/api/v1/projects", map[string]any{"name": uniqueName("guardrails")}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	s.Want(owner, "POST", "/api/v1/guardrails", map[string]string{"name": "check", "type": "builtin.pii", "project_id": "invalid"}, harness.Idempotent(), http.StatusUnprocessableEntity)
	defaults := s.Want(owner, "POST", "/api/v1/guardrails", map[string]string{"name": "defaults", "type": "builtin.pii", "project_id": project}, harness.Idempotent(), http.StatusCreated)
	if got := sameJSON(t, defaults["configuration"]); got != "{}" {
		t.Fatalf("default PII configuration = %s", got)
	}

	credential := s.Want(owner, "POST", "/api/v1/guardrail-credentials", map[string]any{
		"project_id": project, "name": "vendor", "credential": map[string]any{"api_key": "journey-secret-value"},
	}, harness.Idempotent(), http.StatusCreated)
	credentialID := credential["id"].(string)
	status, raw := s.Do(owner, "GET", "/api/v1/guardrail-credentials", nil, nil)
	if status != http.StatusOK || !strings.Contains(string(raw), credentialID) || strings.Contains(string(raw), "journey-secret-value") {
		t.Fatalf("credential list: %s", describe(status, raw))
	}
	if got := s.Want(owner, "GET", "/api/v1/guardrail-credentials/"+credentialID, nil, nil, http.StatusOK); got["project_id"] != project || got["name"] != "vendor" {
		t.Fatalf("credential = %v", got)
	}

	configuration := map[string]any{"endpoint": "https://guard.example.com/v2/guard", "credential_ref": credentialID, "content_egress": true}
	external := s.Want(owner, "POST", "/api/v1/guardrails", map[string]any{
		"name": "vendor", "type": "lakera", "project_id": project, "configuration": configuration, "timeout_ms": 500, "on_error": "fail_open",
	}, harness.Idempotent(), http.StatusCreated)
	if sameJSON(t, external["configuration"]) != sameJSON(t, configuration) || external["on_error"] != "fail_open" {
		t.Fatalf("external guardrail did not round-trip its configuration: %v", external)
	}

	created := s.Want(owner, "POST", "/api/v1/guardrails", map[string]any{
		"name": "keywords", "type": "builtin.keywords", "project_id": project, "configuration": map[string]any{"words": []string{"forbidden"}},
	}, harness.Idempotent(), http.StatusCreated)
	guardrail := "/api/v1/guardrails/" + created["id"].(string)
	s.Want(owner, "PUT", guardrail, json.RawMessage(`{"name":"keywords","timeout_ms":0,"configuration":{"words":["sample"]}}`), harness.Idempotent(harness.ETag(created)), http.StatusUnprocessableEntity)
	change := map[string]any{"name": "keywords", "configuration": map[string]any{"words": []string{"forbidden", "banned"}}}
	once := harness.Idempotent(harness.ETag(created))
	updated := s.Want(owner, "PUT", guardrail, change, once, http.StatusOK)
	if replayed := s.Want(owner, "PUT", guardrail, change, once, http.StatusOK); replayed["revision_id"] != updated["revision_id"] || updated["revision"] != float64(2) {
		t.Fatalf("idempotent update = %v, first = %v", replayed, updated)
	}
	first := s.Want(owner, "GET", guardrail+"/revisions/"+created["revision_id"].(string), nil, nil, http.StatusOK)
	if sameJSON(t, first["configuration"]) != `{"words":["forbidden"]}` {
		t.Fatalf("first revision = %v", first)
	}
	s.Want(owner, "POST", guardrail+"/activate", map[string]string{"revision_id": "invalid"}, harness.Idempotent(harness.ETag(updated)), http.StatusUnprocessableEntity)
	s.Want(owner, "POST", guardrail+"/activate", map[string]any{"revision_id": updated["revision_id"]}, harness.Idempotent(harness.ETag(updated)), http.StatusNoContent)

	entry := map[string]any{"guardrail_id": created["id"], "revision_id": updated["revision_id"], "phase": "input", "action": "block"}
	policy := s.Want(owner, "POST", "/api/v1/guardrail-policies", map[string]any{"name": "journey", "project_id": project, "entries": []any{entry}}, harness.Idempotent(), http.StatusCreated)
	policyPath := "/api/v1/guardrail-policies/" + policy["policy_id"].(string)
	s.Want(owner, "POST", policyPath+"/activate", map[string]any{"revision_id": policy["revision_id"]}, harness.Idempotent(harness.ETag(policy)), http.StatusNoContent)
	attachment := s.Want(owner, "POST", "/api/v1/guardrail-attachments", map[string]any{
		"scope": "project", "scope_id": project, "policy_revision_id": policy["revision_id"], "order": 0,
	}, harness.Idempotent(), http.StatusCreated)

	current := s.Want(owner, "GET", policyPath, nil, nil, http.StatusOK)
	revised := s.Want(owner, "PUT", policyPath, map[string]any{"name": "journey-revised", "entries": []any{entry}}, harness.Idempotent(harness.ETag(current)), http.StatusOK)
	if revised["revision"] != float64(2) || revised["active_revision_id"] != policy["revision_id"] {
		t.Fatalf("revised policy = %v", revised)
	}
	s.Want(owner, "POST", policyPath+"/activate", map[string]any{"revision_id": revised["revision_id"]}, harness.Idempotent(harness.ETag(revised)), http.StatusNoContent)
	if original := s.Want(owner, "GET", policyPath+"/revisions/"+policy["revision_id"].(string), nil, nil, http.StatusOK); original["revision_id"] != policy["revision_id"] || original["revision"] != float64(1) {
		t.Fatalf("first policy revision = %v", original)
	}
	attached := listedAttachment(t, s, owner, attachment["id"].(string))
	replaced := s.Want(owner, "PUT", "/api/v1/guardrail-attachments/"+attachment["id"].(string), map[string]any{"policy_revision_id": revised["revision_id"]}, harness.Idempotent(harness.ETag(attached)), http.StatusOK)
	if replaced["policy_revision_id"] != revised["revision_id"] || replaced["etag"] == attached["etag"] {
		t.Fatalf("replaced attachment = %v", replaced)
	}

	evaluation := s.Want(owner, "POST", "/api/v1/guardrails/evaluate", map[string]any{
		"policy_revision_id": revised["revision_id"], "phase": "input",
		"segments": []any{map[string]any{"id": "m1", "role": "user", "text": "this is banned content"}},
	}, nil, http.StatusOK)
	decisions := items(evaluation["decisions"])
	if evaluation["blocked"] != true || len(decisions) != 1 || decisions[0]["outcome"] != "blocked" || decisions[0]["guardrail_id"] != created["id"] {
		t.Fatalf("evaluation = %v", evaluation)
	}
	s.Want(owner, "POST", "/api/v1/guardrails/evaluate", map[string]string{"policy_revision_id": text(revised, "revision_id"), "phase": "input"}, nil, http.StatusUnprocessableEntity)

	fixtureRun := map[string]any{
		"baseline_policy_revision_id": policy["revision_id"], "candidate_policy_revision_id": revised["revision_id"], "synthetic": true,
		"fixtures": []any{
			map[string]any{"id": "allow-case", "phase": "input", "text": "a friendly journey note", "expected": "allow"},
			map[string]any{"id": "block-case", "phase": "input", "text": "this is banned content", "expected": "block"},
		},
	}
	status, raw = s.Do(owner, "POST", "/api/v1/guardrails/run-fixtures", fixtureRun, nil)
	if status != http.StatusOK || strings.Contains(string(raw), "friendly journey") || strings.Contains(string(raw), "banned content") {
		t.Fatalf("fixture run: %s", describe(status, raw))
	}
	var fixtureReport struct {
		Passed  bool `json:"passed"`
		Results []struct {
			ID     string `json:"id"`
			Passed bool   `json:"passed"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &fixtureReport); err != nil || !fixtureReport.Passed || len(fixtureReport.Results) != 2 || !fixtureReport.Results[0].Passed || !fixtureReport.Results[1].Passed {
		t.Fatalf("fixture report = %s, %v", raw, err)
	}

	externalPath := "/api/v1/guardrails/" + text(external, "id")
	renamed := s.Want(owner, "PUT", externalPath, map[string]string{"name": "renamed"}, harness.Idempotent(harness.ETag(external)), http.StatusOK)
	if renamed["name"] != "renamed" || sameJSON(t, renamed["configuration"]) != sameJSON(t, configuration) || renamed["timeout_ms"] != external["timeout_ms"] || renamed["on_error"] != external["on_error"] {
		t.Fatalf("renaming changed evaluator settings: %v", renamed)
	}
	s.Want(owner, "POST", externalPath+"/activate", map[string]string{"revision_id": text(renamed, "revision_id")}, harness.Idempotent(harness.ETag(renamed)), http.StatusNoContent)
	vendorPolicy := s.Want(owner, "POST", "/api/v1/guardrail-policies", map[string]any{
		"name": "vendor-policy", "project_id": project,
		"entries": []any{map[string]any{"guardrail_id": external["id"], "revision_id": renamed["revision_id"], "phase": "input", "action": "block"}},
	}, harness.Idempotent(), http.StatusCreated)
	unsupportedRun := map[string]any{
		"baseline_policy_revision_id": vendorPolicy["revision_id"], "candidate_policy_revision_id": vendorPolicy["revision_id"], "synthetic": true,
		"fixtures": []any{map[string]any{"id": "allow-case", "phase": "input", "text": "a friendly journey note", "expected": "allow"}},
	}
	if problem := s.Want(owner, "POST", "/api/v1/guardrails/run-fixtures", unsupportedRun, nil, http.StatusUnprocessableEntity); !strings.HasSuffix(problem["type"].(string), "/guardrail_fixture_unsupported") {
		t.Fatalf("unsupported fixture run = %v", problem)
	}

	detach := harness.Idempotent(harness.ETag(replaced))
	s.Want(owner, "DELETE", "/api/v1/guardrail-attachments/"+attachment["id"].(string), nil, detach, http.StatusNoContent)
	s.Want(owner, "DELETE", "/api/v1/guardrail-attachments/"+attachment["id"].(string), nil, detach, http.StatusNoContent)
	if status, raw := s.Do(owner, "GET", "/api/v1/guardrail-attachments", nil, nil); strings.Contains(string(raw), attachment["id"].(string)) {
		t.Fatalf("detached attachment is still listed: %s", describe(status, raw))
	}

	livePolicy := s.Want(owner, "GET", policyPath, nil, nil, http.StatusOK)
	s.Want(owner, "DELETE", policyPath, nil, harness.Idempotent(harness.ETag(livePolicy)), http.StatusNoContent)
	if retiredPolicy := s.Want(owner, "GET", policyPath, nil, nil, http.StatusOK); retiredPolicy["retired_at"] == nil {
		t.Fatalf("retired policy = %v", retiredPolicy)
	}

	live := s.Want(owner, "GET", guardrail, nil, nil, http.StatusOK)
	s.Want(owner, "DELETE", guardrail, nil, harness.Idempotent(harness.ETag(live)), http.StatusNoContent)
	retired := s.Want(owner, "GET", guardrail, nil, nil, http.StatusOK)
	if retired["retired_at"] == nil {
		t.Fatalf("retired guardrail = %v", retired)
	}
	if problem := s.Want(owner, "PUT", guardrail, change, harness.Idempotent(harness.ETag(retired)), http.StatusConflict); !strings.HasSuffix(problem["type"].(string), "/guardrail_retired") {
		t.Fatalf("changing a retired guardrail = %v", problem)
	}

	if problem := s.Want(owner, "DELETE", "/api/v1/guardrail-credentials/"+credentialID, nil, harness.Idempotent(map[string]string{"If-Match": `"` + credentialID + `"`}), http.StatusConflict); !strings.HasSuffix(problem["type"].(string), "/guardrail_credential_in_use") {
		t.Fatalf("deleting a referenced credential = %v", problem)
	}
	unused := s.Want(owner, "POST", "/api/v1/guardrail-credentials", map[string]any{
		"project_id": project, "name": "unused", "credential": map[string]any{"api_key": "unused-secret-value"},
	}, harness.Idempotent(), http.StatusCreated)["id"].(string)
	s.Want(owner, "DELETE", "/api/v1/guardrail-credentials/"+unused, nil, harness.Idempotent(map[string]string{"If-Match": `"` + unused + `"`}), http.StatusNoContent)
	s.Want(owner, "GET", "/api/v1/guardrail-credentials/"+unused, nil, nil, http.StatusNotFound)

	testGuardrailPluginPins(t, s, owner, project)

	resources := []string{credentialID, unused, external["id"].(string), created["id"].(string), policy["policy_id"].(string), attachment["id"].(string)}
	rows, err := s.Pool.Query(t.Context(), `SELECT DISTINCT action COLLATE "C" FROM olp.audit WHERE resource_id::text=ANY($1) ORDER BY 1`, resources)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"guardrail.activate", "guardrail.attach", "guardrail.attachment.replace", "guardrail.content_egress_acknowledged",
		"guardrail.create", "guardrail.credential.create", "guardrail.credential.delete", "guardrail.detach",
		"guardrail.retire", "guardrail.update", "guardrail_policy.create", "guardrail_policy.retire", "guardrail_policy.update",
	}
	if !slices.Equal(actions, want) {
		t.Fatalf("audit actions = %v, want %v", actions, want)
	}
}

func listedAttachment(t *testing.T, s *service, owner *harness.Caller, id string) map[string]any {
	t.Helper()
	for _, attachment := range items(s.Want(owner, "GET", "/api/v1/guardrail-attachments", nil, nil, http.StatusOK)["items"]) {
		if attachment["id"] == id {
			return attachment
		}
	}
	t.Fatalf("attachment %s is not listed", id)
	return nil
}

func testGuardrailPluginPins(t *testing.T, s *service, owner *harness.Caller, project string) {
	t.Helper()
	const digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO olp.plugins(digest, abi_version, manifest, module, size_bytes, etag, installed_by)
		SELECT $1, 2, '{"name":"guardrail-fixture","version":"0.1.0","origins":[],"capabilities":{"guardrail":true}}', '\x0061736d01000000'::bytea, 8, gen_random_uuid(), id FROM olp.users WHERE email='owner@example.com'`, digest); err != nil {
		t.Fatal(err)
	}
	pluginPath := "/api/v1/plugins/" + digest
	installed := s.Want(owner, "GET", pluginPath, nil, nil, http.StatusOK)
	definition := s.Want(owner, "POST", "/api/v1/guardrails", map[string]any{
		"name": "plugin-pin", "type": "plugin", "project_id": project,
		"configuration": map[string]any{"plugin_id": "guardrail-fixture", "plugin_version": digest},
	}, harness.Idempotent(), http.StatusCreated)
	problem := s.Want(owner, "DELETE", pluginPath, nil, harness.Idempotent(harness.ETag(installed)), http.StatusConflict)
	if !strings.HasSuffix(problem["type"].(string), "/plugin_pinned") {
		t.Fatalf("uninstall with active guardrail = %v", problem)
	}
	s.Want(owner, "GET", pluginPath, nil, nil, http.StatusOK)
	s.Want(owner, "DELETE", "/api/v1/guardrails/"+definition["id"].(string), nil, harness.Idempotent(harness.ETag(definition)), http.StatusNoContent)
	s.Want(owner, "DELETE", pluginPath, nil, harness.Idempotent(harness.ETag(installed)), http.StatusNoContent)
}
