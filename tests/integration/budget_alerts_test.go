//go:build integration

package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestBudgetAlertsUseEffectiveCalendarAllowance(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	owner := limits.AggregateBudgetID("project", f.projectID)
	mustExec(t, pool, `UPDATE olp.projects SET budget_policy='{"daily_cost_limit":"10","rollover_unused_cap":"3"}' WHERE id=$1`, f.projectID)
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,project_id) VALUES($1,$2)`, owner, f.projectID)
	mustExec(t, pool, `INSERT INTO olp.aggregate_cost_windows(account_id,window_kind,window_id,accrued)
        SELECT $1,'day',window_id,14 FROM olp.budget_window('day',now())`, owner)
	mustExec(t, pool, `INSERT INTO olp.budget_window_rollovers(owner_id,window_kind,window_id,rollover_credit)
        SELECT $1,'day',window_id,3 FROM olp.budget_window('day',now())`, owner)
	mustExec(t, pool, `INSERT INTO olp.budget_increases(id,owner_id,project_id,target,window_kind,window_id,amount,reason,starts_at,expires_at,window_ends_at,created_by,etag)
        SELECT uuidv7(),$1,$2,'{}','day',window_id,2,'temporary increase',now()-interval '1 minute',end_at,end_at,$3,uuidv7()
        FROM olp.budget_window('day',now())`, owner, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,window_kind,threshold_percent,etag,created_by)
        VALUES(uuidv7(),'threshold',$1,'budget.threshold','project',$1,'day',100,uuidv7(),$2),
              (uuidv7(),'exhaustion',$1,'budget.exhausted',NULL,NULL,NULL,NULL,uuidv7(),$2)`, f.projectID, f.ownerID)
	count := func(want int) {
		t.Helper()
		deliverNotifications(t, pool, nil)
		var total, correct int
		err := pool.QueryRow(t.Context(), `SELECT count(*),count(*) FILTER (
            WHERE (evidence->>'limit')::numeric=15 AND evidence->>'window_kind'='day'
            AND (evidence->>'accrued')::numeric=15 AND evidence->>'subject_id'=$1
        ) FROM olp.alert_findings WHERE status='open'`, f.projectID).Scan(&total, &correct)
		if err != nil || total != want || correct != want {
			t.Fatalf("found %d alerts with %d correct, want %d: %v", total, correct, want, err)
		}
	}
	count(0)
	mustExec(t, pool, `UPDATE olp.aggregate_cost_windows SET accrued=15 WHERE account_id=$1`, owner)
	count(2)
}

func TestBudgetExhaustionUsesTierCustomAndLifetimeWindows(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	digest := strings.Repeat("a", 64)
	projectUser := limits.EndUserProjectID(f.projectID, digest)
	keyUser := limits.EndUserKeyID(f.keyID, digest)
	group := uuid.NewString()
	anchor := time.Now().UTC().Add(-80 * time.Minute).Truncate(time.Second)
	current := anchor.Add(time.Hour).Unix()
	mustExec(t, pool, `UPDATE olp.projects SET
        end_user_policy='{"defaults":{"total_cost_limit":"1","budget_duration":"1h"}}',
        limit_templates='{"gold":{"total_cost_limit":"20","budget_duration":"1h","cost_basis":"charge","rollover_unused_cap":"3"}}'
        WHERE id=$1`, f.projectID)
	mustExec(t, pool, `UPDATE olp.api_keys SET created_at=$2,policy='{"total_cost_limit":"10","end_user_policy":{"defaults":{"total_cost_limit":"40"}}}'
        WHERE id=$1`, f.keyID, anchor)
	mustExec(t, pool, `INSERT INTO olp.api_key_cost_windows(api_key_id,window_kind,window_id,accrued,unpriced_attempts)
        VALUES($1,'total',$2,10,0)`, f.keyID, anchor.Unix())
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,total_cost_limit,budget_duration,total_anchor_at,etag,created_by)
        VALUES($1,'Group',$2,30,'1h',$3,uuidv7(),$4)`, group, f.projectID, anchor, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.budget_group_cost_windows(budget_group_id,window_kind,window_id,accrued,unpriced_attempts)
        VALUES($1,'total',$2,30,0)`, group, current)
	mustExec(t, pool, `INSERT INTO olp.project_end_users(project_id,end_user_digest,limit_template,limits,etag)
      VALUES($1,$2,'gold','{"total_cost_limit":"15","budget_duration":"1h"}',uuidv7())`, f.projectID, digest)
	mustExec(t, pool, `INSERT INTO olp.end_user_accounts(id,api_key_id,project_id,end_user_digest,total_anchor_at)
        VALUES($1,NULL,$2,$3,$4), ($5,$6,NULL,$3,$4)`, projectUser, f.projectID, digest, anchor, keyUser, f.keyID)
	mustExec(t, pool, `INSERT INTO olp.end_user_cost_windows(account_id,window_kind,window_id,accrued,charged,unpriced_attempts)
        VALUES($1,'total',$2,99,17,0), ($1,'total',$3,99,99,0), ($4,'total',$3,40,0,0)`, projectUser, current, anchor.Unix(), keyUser)
	mustExec(t, pool, `INSERT INTO olp.budget_window_rollovers(owner_id,window_kind,window_id,rollover_credit)
        VALUES($1,'total',$2,3)`, projectUser, current)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,etag,created_by)
        VALUES(uuidv7(),'exhaustion',$1,'budget.exhausted',uuidv7(),$2)`, f.projectID, f.ownerID)
	check := func(want int) {
		t.Helper()
		deliverNotifications(t, pool, nil)
		var count, correct int
		err := pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (
           WHERE evidence->>'window_kind'='total' AND (evidence->>'accrued')::numeric=(evidence->>'limit')::numeric
           AND (evidence->>'limit')::numeric=CASE evidence->>'subject_id'
             WHEN $1 THEN 10 WHEN $2 THEN 30 WHEN $3 THEN 40 WHEN $4 THEN 18 END
           AND (evidence->>'window_id')::bigint=CASE WHEN evidence->>'subject_id' IN ($1,$3) THEN $5::bigint ELSE $6::bigint END
        ) FROM olp.alert_findings WHERE status='open'`, f.keyID, group, keyUser, projectUser, anchor.Unix(), current).Scan(&count, &correct)
		if err != nil || count != want || correct != want {
			t.Fatalf("open %d, correct %d, want %d: %v", count, correct, want, err)
		}
	}
	// The named tier charges against the tighter inline cap plus carryover.
	// Its previous window, raw provider cost and project default must not fire.
	check(3)
	mustExec(t, pool, `UPDATE olp.end_user_cost_windows SET charged=18 WHERE account_id=$1 AND window_id=$2`, projectUser, current)
	check(4)
	mustExec(t, pool, `UPDATE olp.end_user_cost_windows SET charged=17 WHERE account_id=$1 AND window_id=$2`, projectUser, current)
	check(3)
}
