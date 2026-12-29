//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestInAppAlertsLifecycle(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	owner := notificationManagement(t, pool, f)
	const path = "/api/v1/notifications/alerts"
	const rules = "/api/v1/notifications/rules"
	mustExec(t, pool, `UPDATE olp.api_keys SET expires_at=now()+interval '1 hour' WHERE id=$1`, f.keyID)
	body := fmt.Sprintf(`{"name":"Upcoming expiry","event":"key.expiring","project_id":"%s","subject_kind":"api_key","subject_id":"%s"}`, f.projectID, f.keyID)
	result := expectStatus(t, "create without destination", owner.call(t, "POST", rules, "", body), http.StatusCreated)
	var rule struct {
		ID            string  `json:"id"`
		DestinationID *string `json:"destination_id"`
	}
	if err := json.Unmarshal(result.body, &rule); err != nil || rule.ID == "" || rule.DestinationID != nil {
		t.Fatalf("invalid rule: %s %v", result.body, err)
	}
	deliverNotifications(t, pool, nil)
	assertCount := func(client *managementClient, want int) {
		t.Helper()
		response := expectStatus(t, "bell", client.call(t, "GET", path+"/count", "", ""), http.StatusOK)
		var count struct {
			Open int `json:"open_count"`
		}
		if err := json.Unmarshal(response.body, &count); err != nil || count.Open != want {
			t.Fatalf("count=%s want %d: %v", response.body, want, err)
		}
	}
	assertCount(owner, 1)
	type finding struct{ ID, ETag, Status string }
	list := func(client *managementClient) []finding {
		t.Helper()
		response := expectStatus(t, "list", client.call(t, "GET", path+"?event=key.expiring&project_id="+f.projectID, "", ""), http.StatusOK)
		var page struct {
			Items []finding `json:"items"`
		}
		if err := json.Unmarshal(response.body, &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	items := list(owner)
	if len(items) != 1 || items[0].Status != "open" || items[0].ETag == "" {
		t.Fatalf("findings=%+v", items)
	}
	id := items[0].ID
	detail := path + "/" + id
	var sent int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.notification_deliveries WHERE rule_id=$1`, rule.ID).Scan(&sent); err != nil || sent != 0 {
		t.Fatalf("outbound deliveries=%d: %v", sent, err)
	}
	scoped := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Scoped operator','operator','assigned',$1::uuid)`, scoped)
	outsider := owner.as(t, scoped)
	assertCount(outsider, 0)
	if len(list(outsider)) != 0 {
		t.Fatal("project alert visible outside its project")
	}
	expectStatus(t, "invisible", outsider.call(t, "GET", detail, "", ""), http.StatusNotFound)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'viewer',$3)`, f.projectID, scoped, f.ownerID)
	assertCount(outsider, 1)
	const dismiss = `{"status":"dismissed"}`
	expectStatus(t, "viewer cannot triage", outsider.call(t, "PATCH", detail, items[0].ETag, dismiss), http.StatusForbidden)
	deliverNotifications(t, pool, nil)
	dismissed := expectStatus(t, "dismiss", owner.call(t, "PATCH", detail, items[0].ETag, dismiss), http.StatusOK)
	assertCount(owner, 0)
	expectStatus(t, "stale update", owner.call(t, "PATCH", detail, items[0].ETag, `{"status":"open"}`), http.StatusPreconditionFailed)
	deliverNotifications(t, pool, nil)
	assertCount(owner, 0)
	expectStatus(t, "reopen", owner.call(t, "PATCH", detail, dismissed.etag, `{"status":"open"}`), http.StatusOK)
	mustExec(t, pool, `UPDATE olp.api_keys SET expires_at=now()+interval '7 days' WHERE id=$1`, f.keyID)
	deliverNotifications(t, pool, nil)
	if current := list(owner); len(current) != 1 || current[0].Status != "resolved" {
		t.Fatalf("superseded expiry remained open: %+v", current)
	}
	var changes int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.audit WHERE action='alert_finding.update' AND resource_id=$1 AND project_id=$2`, id, f.projectID).Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("audit changes=%d: %v", changes, err)
	}
}

func TestDefaultAlertsRespectRuleCap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	mustExec(t, pool, `INSERT INTO olp.notification_rules (id,name,event,enabled,etag,created_by,configuration)
        SELECT uuidv7(),'Custom','budget.exhausted',true,uuidv7(),$1,'{}'
        FROM generate_series(1,$2::int)`, f.ownerID, notifications.EvaluatedRuleLimit-1)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := notifications.SeedDefaultInstallationRules(ctx, tx, f.ownerID); err != nil {
			return err
		}
		return notifications.SeedDefaultProjectRules(ctx, tx, f.projectID, f.ownerID)
	}); err != nil {
		t.Fatal(err)
	}
	var rules int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.notification_rules`).Scan(&rules); err != nil || rules != notifications.EvaluatedRuleLimit {
		t.Fatalf("rules=%d: %v", rules, err)
	}
}
