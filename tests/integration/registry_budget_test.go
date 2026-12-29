//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/retention"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestRegistryBudgetFirstUse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := projectClient(t, pool, f.ownerID)
	base := "/api/v1/projects/" + f.projectID
	path := base + "/end-users"
	mustExec(t, pool, `UPDATE olp.projects SET limit_templates='{"gold":{"total_cost_limit":"5","budget_duration":"1h"}}' WHERE id=$1`, f.projectID)
	const create = `{"end_user_id":"new-customer","limit_template":"gold"}`
	actor := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Scoped operator','operator','assigned',$1::uuid)`, actor)
	member := client.as(t, actor)
	expectStatus(t, "unassigned project", member.call(t, "POST", path, "", create), http.StatusNotFound)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'viewer',$3)`, f.projectID, actor, f.ownerID)
	expectStatus(t, "viewer cannot create", member.call(t, "POST", path, "", create), http.StatusForbidden)
	mustExec(t, pool, `UPDATE olp.project_members SET role='manager' WHERE project_id=$1 AND user_id=$2`, f.projectID, actor)
	created := expectStatus(t, "manager creates", member.call(t, "POST", path, "", create), http.StatusCreated)
	if strings.Contains(string(created.body), "new-customer") {
		t.Fatal("returned the raw end-user identifier")
	}
	expectStatus(t, "bulk", member.call(t, "POST", path+"/bulk", "", `{"items":[{"end_user_id":"bulk","limits":{"total_cost_limit":"5","budget_duration":"1h"}}]}`), http.StatusOK)
	putDigest := client.access.DigestEndUser(&f.projectID, "put")
	expectStatus(t, "put", member.call(t, "PUT", path+"/"+putDigest, "", `{"limit_template":"gold"}`), http.StatusCreated)
	snapshots, err := ledger.Snapshots(ctx, pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	runner := newRunner(t)
	for _, name := range []string{"new-customer", "bulk", "put"} {
		digest := client.access.DigestEndUser(&f.projectID, name)
		id := limits.EndUserProjectID(f.projectID, digest)
		index := slices.IndexFunc(snapshots, func(s limits.Snapshot) bool { return s.OwnerID == id && s.Basis == limits.BasisCost })
		if index < 0 || !snapshots[index].Windows.HasTotal {
			t.Fatalf("no pre-provisioned budget for %s", name)
		}
		if _, err := runner.InstallSnapshot(ctx, snapshots[index], &scripts.Durable{Open: "0"}); err != nil {
			t.Fatal(err)
		}
		caps := scripts.BudgetCaps(*limits.BudgetWithTotal(limits.Owner{ID: id, Kind: limits.OwnerEndUser, Basis: limits.BasisCost}, nil, nil, nil, new("5"), new("1h"), ""))
		if err := runner.ReserveCost(ctx, caps, "3", uuid.NewString(), time.Minute); err != nil {
			t.Fatalf("first admission failed: %v", err)
		}
		if err := runner.ReserveCost(ctx, caps, "3", uuid.NewString(), time.Minute); err == nil {
			t.Fatal("allowed reservations above the tier cap")
		}
	}
}

func TestRegistryBudgetActivation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := projectClient(t, pool, f.ownerID)
	base := "/api/v1/projects/" + f.projectID
	path := base + "/end-users"
	digest := client.access.DigestEndUser(&f.projectID, "customer")
	id := limits.EndUserProjectID(f.projectID, digest)
	keyUserID := limits.EndUserKeyID(f.keyID, digest)
	group := uuid.NewString()
	setTemplate := func(value string) {
		t.Helper()
		expectStatus(t, "edit template", client.call(t, "PUT", base+"/limit-templates", "", `{"templates":{"gold":`+value+`}}`), http.StatusOK)
	}
	const rateOnly = `{"requests_per_minute":10}`
	const total = `{"total_cost_limit":"10","budget_duration":"1h"}`
	setTemplate(rateOnly)
	mustExec(t, pool, `UPDATE olp.api_keys SET policy='{"end_user_policy":{"limit_template":"gold"}}' WHERE id=$1`, f.keyID)
	mustExec(t, pool, `INSERT INTO olp.end_user_accounts(id,api_key_id,end_user_digest,created_at) VALUES($1,$2,$3,now()-interval '1 day')`, keyUserID, f.keyID, digest)
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,limit_template,etag,created_by,created_at) VALUES($1,'member',$2,'gold',uuidv7(),$3,now()-interval '1 day')`, group, f.projectID, f.ownerID)
	expectStatus(t, "create", client.call(t, "POST", path, "", `{"end_user_id":"customer","limit_template":"gold"}`), http.StatusCreated)
	const readAnchors = `SELECT
        (SELECT total_anchor_at FROM olp.end_user_accounts WHERE id=$1),
        (SELECT total_anchor_at FROM olp.end_user_accounts WHERE id=$2),
        (SELECT total_anchor_at FROM olp.budget_groups WHERE id=$3)`
	check := func(project, key, groupActive bool) *time.Time {
		t.Helper()
		var a, b, c *time.Time
		if err := pool.QueryRow(ctx, readAnchors, id, keyUserID, group).Scan(&a, &b, &c); err != nil || (a != nil) != project || (b != nil) != key || (c != nil) != groupActive {
			t.Fatalf("anchors=(%v,%v,%v): %v", a, b, c, err)
		}
		return a
	}
	check(false, false, false)
	setTemplate(total)
	first := check(true, true, true)
	setTemplate(`{"total_cost_limit":"15","budget_duration":"1h"}`)
	if !first.Equal(*check(true, true, true)) {
		t.Fatal("editing an active cap reset its anchor")
	}
	expectStatus(t, "override", client.call(t, "PUT", path+"/"+digest, "", `{"limits":`+total+`}`), http.StatusOK)
	setTemplate(rateOnly)
	if !first.Equal(*check(true, false, false)) {
		t.Fatal("unrelated template update reset the custom limit")
	}
	expectStatus(t, "detach", client.call(t, "PUT", path+"/"+digest, "", `{"blocked":true}`), http.StatusOK)
	check(false, false, false)
	expectStatus(t, "reactivate", client.call(t, "POST", path+"/bulk", "", `{"items":[{"end_user_id":"customer","limits":`+total+`}]}`), http.StatusOK)
	if !check(true, false, false).After(*first) {
		t.Fatal("reactivation kept the historical anchor")
	}
	expectStatus(t, "delete", client.call(t, "DELETE", path+"/"+digest, "", ""), http.StatusNoContent)
	check(false, false, false)
}

func TestRegistryBudgetRetention(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	digest := fmt.Sprintf("%064x", 42)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	at := func(minute int) time.Time { return hour.Add(time.Duration(minute) * time.Minute) }
	mustExec(t, pool, `UPDATE olp.pricing_revisions SET effective_at=$1`, hour)
	mustExec(t, pool, `UPDATE olp.api_keys SET policy='{"end_user_policy":{"defaults":{"total_cost_limit":"20"}}}' WHERE id=$1`, f.keyID)
	mustExec(t, pool, `UPDATE olp.projects SET limit_templates='{"gold":{"total_cost_limit":"10","budget_duration":"10m"}}' WHERE id=$1`, f.projectID)
	mustExec(t, pool, `INSERT INTO olp.project_end_users(project_id,end_user_digest,limit_template,etag) VALUES($1,$2,'gold',uuidv7())`, f.projectID, digest)
	mustExec(t, pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.usage_days','1',uuidv7(),$1) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, f.ownerID)
	for _, minute := range []int{3, 7, 15, 18} {
		f.observedAt = at(minute)
		event := f.event(f.attempt(1))
		event.EndUserDigest = digest
		record, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(ctx, pool, record); err != nil {
			t.Fatal(err)
		}
	}
	if report, err := retention.RunMaintenance(ctx, pool, hour.Add(48*time.Hour), maintenancePurges()); err != nil || report.UsageRows != 4 {
		t.Fatalf("rollup: %+v %v", report, err)
	}
	mustExec(t, pool, `DELETE FROM olp.end_user_cost_windows`)
	if _, err := ledger.Snapshots(ctx, pool, at(19)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := pool.QueryRow(ctx, `WITH usage AS (
        SELECT SUM(estimated_cost)/4 AS unit_cost FROM olp.attempt_usage_hourly WHERE api_key_id=$1
    ) SELECT unit_cost>0 AND
      (SELECT accrued FROM olp.end_user_cost_windows WHERE account_id=$2 AND window_kind='total')=4*unit_cost AND
      (SELECT accrued FROM olp.end_user_cost_windows WHERE account_id=$3 AND window_kind='total')=2*unit_cost
    FROM usage`, f.keyID, limits.EndUserKeyID(f.keyID, digest), limits.EndUserProjectID(f.projectID, digest)).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected all four charges in lifetime and two in active custom window: %v", err)
	}
}
