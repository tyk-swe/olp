//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/tests/harness"
)

type recordingSpendRefresher struct {
	mu        sync.Mutex
	snapshots []limits.Snapshot
}

func (r *recordingSpendRefresher) InstallResetSnapshots(_ context.Context, snapshots []limits.Snapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshots = append(r.snapshots, snapshots...)
	return nil
}

func (r *recordingSpendRefresher) take() []limits.Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]limits.Snapshot(nil), r.snapshots...)
	r.snapshots = nil
	return out
}

func TestSharedBudgetSpendResetLedgerAndValkey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	projectID, orgID := f.projectID, uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.organizations(id,name,etag,created_by) VALUES($1,'Reset Org',$2,$3)`, orgID, uuid.NewString(), f.ownerID)
	mustExec(t, pool, `UPDATE olp.projects SET organization_id=$1 WHERE id=$2`, orgID, projectID)
	var instID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM olp.installation LIMIT 1`).Scan(&instID); err != nil {
		t.Fatal(err)
	}

	groupID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,daily_cost_limit,monthly_cost_limit,total_cost_limit,etag,created_by) VALUES($1,'Reset Group',$2,10,50,100,$3,(SELECT id FROM olp.users LIMIT 1))`, groupID, projectID, uuid.NewString())
	mustExec(t, pool, `UPDATE olp.projects SET budget_policy='{"daily_cost_limit":"10","monthly_cost_limit":"50","total_cost_limit":"100"}' WHERE id=$1`, projectID)
	mustExec(t, pool, `UPDATE olp.organizations SET budget_policy='{"daily_cost_limit":"10","monthly_cost_limit":"50","total_cost_limit":"100"}' WHERE id=$1`, orgID)
	mustExec(t, pool, `UPDATE olp.installation SET budget_policy='{"daily_cost_limit":"10","monthly_cost_limit":"50","total_cost_limit":"100"}' WHERE id=$1`, instID)

	beforeReset := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
	reqID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.requests (id, runtime_generation_id, api_key_id, route_slug, operation, surface, started_at, status_code, attempt_count, attribution, origin)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'test-route', 'generation', 'openai-chat', $4, 200, 1, '{}'::jsonb, 'caller')`,
		reqID, f.generationID, f.keyID, beforeReset)
	mustExec(t, pool, `INSERT INTO olp.usage_request_anchors (request_id, request_started_at) VALUES ($1::uuid, $2)`, reqID, beforeReset)
	mustExec(t, pool, `INSERT INTO olp.attempt_usage_facts (
			event_id, attempt_id, request_id, request_started_at, attempt_ordinal, observed_at,
			provider_id, route_slug, upstream_model, api_key_id, budget_group_id, operation, surface,
			attribution, end_user_digest, model_family, estimate_provenance,
			charge_status, usage_observed, usage_complete,
			input_tokens, output_tokens, estimated_cost, charge, currency, unpriced, budget_exempt,
			request_counted, provider_request_counted, model_request_counted, target_request_counted,
			request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted,
			request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted
		) VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 1, $4,
			$5::uuid, 'test-route', 'test-model', $6::uuid, $7::uuid, 'generation', 'openai-chat',
			'{}'::jsonb, '', 'test-model', '',
			'billable', true, true,
			100, 50, 4.5, 6.0, 'USD', false, false,
			true, true, true, true,
			false, false, false, false,
			false, false, false, false)`,
		uuid.NewString(), uuid.NewString(), reqID, beforeReset, f.providerID, f.keyID, groupID)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	resetAt := time.Now().UTC().Truncate(time.Second)

	groupSnaps, err := ledger.ResetBudgetGroupSpend(ctx, tx, groupID, resetAt)
	if err != nil {
		t.Fatalf("ResetBudgetGroupSpend: %v", err)
	}
	if len(groupSnaps) == 0 {
		t.Fatal("expected ForceReset snapshots for budget group")
	}
	for _, s := range groupSnaps {
		if !s.ForceReset || !isZeroDecimal(s.DailyAccrued) || !isZeroDecimal(s.MonthlyAccrued) {
			t.Fatalf("unexpected budget group reset snapshot: %+v", s)
		}
	}

	// Late usage before resetAt is ignored; usage at resetAt accrues normally.
	for _, at := range []time.Time{resetAt.Add(-time.Second), resetAt} {
		if _, err := ledger.AddDelta(ctx, tx, limits.OwnerGroup, groupID, ledger.Delta{ObservedAt: at, Cost: "2", Charge: "3"}); err != nil {
			t.Fatal(err)
		}
	}
	var groupValid bool
	if err := tx.QueryRow(ctx, `SELECT count(*)=4 AND bool_and(accrued=2 AND charged=3) FROM olp.budget_group_cost_windows WHERE budget_group_id=$1`, groupID).Scan(&groupValid); err != nil || !groupValid {
		t.Fatalf("group balances must include only post-reset usage: valid=%v err=%v", groupValid, err)
	}

	// Aggregate budget resets for project, organization, and installation.
	for level, subjectID := range map[string]string{"project": projectID, "organization": orgID, "installation": instID} {
		snaps, err := ledger.ResetAggregateBudgetSpend(ctx, tx, level, subjectID, resetAt)
		if err != nil {
			t.Fatalf("ResetAggregateBudgetSpend(%s): %v", level, err)
		}
		if len(snaps) == 0 {
			t.Fatalf("expected ForceReset snapshots for %s", level)
		}
		for _, s := range snaps {
			if !s.ForceReset || !isZeroDecimal(s.DailyAccrued) || !isZeroDecimal(s.MonthlyAccrued) {
				t.Fatalf("unexpected %s reset snapshot: %+v", level, s)
			}
		}
	}

	// Historical attempt_usage_facts must remain untouched.
	var factCount int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM olp.attempt_usage_facts WHERE budget_group_id=$1`, groupID).Scan(&factCount); err != nil || factCount != 1 {
		t.Fatalf("attempt_usage_facts must remain intact: count=%d err=%v", factCount, err)
	}

	// Verify Valkey ForceReset immediately clears live accrued spend for budget group.
	runner := newRunner(t)
	caps := scripts.CostCaps{Owner: limits.Owner{Kind: limits.OwnerGroup, ID: groupID, Basis: limits.BasisCost}, Daily: "10"}
	for _, s := range groupSnaps {
		if s.OwnerID == groupID && s.Basis == limits.BasisCost {
			s.ForceReset = false
			s.DailyAccrued = "9"
			if _, err := runner.InstallSnapshot(ctx, s, &scripts.Durable{Open: "0"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := runner.ReserveCost(ctx, caps, "5", uuid.NewString(), time.Minute); refusal(err).Dimension != limits.DimensionDailyCost {
		t.Fatalf("expected pre-reset reservation to be rejected: %v", err)
	}
	if err := admission.NewDurable(runner, nil).InstallResetSnapshots(ctx, groupSnaps); err != nil {
		t.Fatal(err)
	}
	if err := runner.ReserveCost(ctx, caps, "5", uuid.NewString(), time.Minute); err != nil {
		t.Fatalf("expected post-reset reservation to succeed immediately: %v", err)
	}
}

func TestBudgetResetSpendEndpointsRBACETagAndAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	owner, projectID := keyOwner(t, pool)

	orgID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.organizations(id,name,etag,created_by) VALUES($1,'Reset Org',$2,$3)`, orgID, uuid.NewString(), owner)
	mustExec(t, pool, `UPDATE olp.projects SET organization_id=$1 WHERE id=$2`, orgID, projectID)
	viewer := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users (id,email,display_name,role,etag)
		VALUES ($1::uuid,$1::text || '@example.com','Viewer','viewer',$1::uuid)`, viewer)
	refresher := &recordingSpendRefresher{}

	setup := func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		budgets.NewAPI(server, security.store.Installation).WithSpendRefresher(refresher).Register(mux)
	}
	ownerClient := managementHTTPAs(t, pool, owner, setup)
	viewerClient := managementHTTPAs(t, pool, viewer, setup)

	// Create a budget group and configure project/org/installation budgets.
	createResp := expectStatus(t, "create group", ownerClient.call(t, http.MethodPost, "/api/v1/budget-groups", "", fmt.Sprintf(`{"name":"Team Alpha","project_id":%q,"daily_cost_limit":"10","monthly_cost_limit":"50"}`, projectID)), http.StatusCreated)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createResp.body, &created); err != nil {
		t.Fatal(err)
	}
	groupID, groupETag := created.ID, createResp.etag

	// Stale ETag rejected with 412.
	expectStatus(t, "stale group etag", ownerClient.call(t, http.MethodPost, "/api/v1/budget-groups/"+groupID+"/reset-spend", uuid.NewString(), ""), http.StatusPreconditionFailed)
	// Viewer rejected with 403.
	expectStatus(t, "viewer group reset", viewerClient.call(t, http.MethodPost, "/api/v1/budget-groups/"+groupID+"/reset-spend", groupETag, ""), http.StatusForbidden)

	// Valid group reset succeeds.
	resetResp := expectStatus(t, "reset group", ownerClient.call(t, http.MethodPost, "/api/v1/budget-groups/"+groupID+"/reset-spend", groupETag, ""), http.StatusOK)
	var resetBody struct {
		ID           string    `json:"id"`
		ETag         string    `json:"etag"`
		SpendResetAt time.Time `json:"spend_reset_at"`
	}
	if err := json.Unmarshal(resetResp.body, &resetBody); err != nil || resetBody.ID != groupID || resetBody.SpendResetAt.IsZero() {
		t.Fatalf("unexpected group reset response: %s (%v)", resetResp.body, err)
	}
	if snaps := refresher.take(); len(snaps) == 0 {
		t.Fatal("expected SpendRefresher to receive snapshots on group reset")
	}

	// GET budget group reflects spend_reset_at and zeroed spend.
	getGroup := expectStatus(t, "get group", ownerClient.call(t, http.MethodGet, "/api/v1/budget-groups/"+groupID, "", ""), http.StatusOK)
	var groupDetail struct {
		SpendResetAt *time.Time `json:"spend_reset_at"`
		Budget       struct {
			Daily struct {
				Accrued string `json:"accrued"`
			} `json:"daily"`
		} `json:"budget"`
	}
	if err := json.Unmarshal(getGroup.body, &groupDetail); err != nil || groupDetail.SpendResetAt == nil || !isZeroDecimal(groupDetail.Budget.Daily.Accrued) {
		t.Fatalf("unexpected GET group after reset: %s (%v)", getGroup.body, err)
	}

	// Retired budget group cannot be reset (409).
	expectStatus(t, "retire group", ownerClient.call(t, http.MethodDelete, "/api/v1/budget-groups/"+groupID, resetBody.ETag, ""), http.StatusNoContent)
	var retiredETag string
	if err := pool.QueryRow(ctx, `SELECT etag::text FROM olp.budget_groups WHERE id=$1`, groupID).Scan(&retiredETag); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "reset retired group", ownerClient.call(t, http.MethodPost, "/api/v1/budget-groups/"+groupID+"/reset-spend", retiredETag, ""), http.StatusConflict)

	// Project, organization, and installation budget reset endpoints.
	for _, tc := range []struct {
		name      string
		budgetURL string
		action    string
	}{
		{"project", "/api/v1/projects/" + projectID + "/budget", "project.budget.reset_spend"},
		{"organization", "/api/v1/organizations/" + orgID + "/budget", "organization.budget.reset_spend"},
		{"installation", "/api/v1/budgets/installation", "installation.budget.reset_spend"},
	} {
		getBefore := expectStatus(t, "get "+tc.name, ownerClient.call(t, http.MethodGet, tc.budgetURL, "", ""), http.StatusOK)
		resetURL := tc.budgetURL + "/reset-spend"

		expectStatus(t, "viewer "+tc.name, viewerClient.call(t, http.MethodPost, resetURL, getBefore.etag, ""), http.StatusForbidden)
		expectStatus(t, "stale "+tc.name, ownerClient.call(t, http.MethodPost, resetURL, uuid.NewString(), ""), http.StatusPreconditionFailed)

		res := expectStatus(t, "reset "+tc.name, ownerClient.call(t, http.MethodPost, resetURL, getBefore.etag, ""), http.StatusOK)
		if snaps := refresher.take(); len(snaps) == 0 {
			t.Fatalf("expected SpendRefresher to receive snapshots on %s reset", tc.name)
		}
		var out struct {
			ETag         string    `json:"etag"`
			SpendResetAt time.Time `json:"spend_reset_at"`
		}
		if err := json.Unmarshal(res.body, &out); err != nil || out.ETag == "" || out.SpendResetAt.IsZero() {
			t.Fatalf("unexpected %s reset response: %s (%v)", tc.name, res.body, err)
		}

		getAfter := expectStatus(t, "get after "+tc.name, ownerClient.call(t, http.MethodGet, tc.budgetURL, "", ""), http.StatusOK)
		var detail struct {
			SpendResetAt *time.Time `json:"spend_reset_at"`
			Usage        struct {
				Daily struct {
					Accrued string `json:"accrued"`
				} `json:"daily"`
				Weekly struct {
					Accrued string `json:"accrued"`
				} `json:"weekly"`
				Monthly struct {
					Accrued string `json:"accrued"`
				} `json:"monthly"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(getAfter.body, &detail); err != nil || detail.SpendResetAt == nil || !isZeroDecimal(detail.Usage.Daily.Accrued) || !isZeroDecimal(detail.Usage.Weekly.Accrued) || !isZeroDecimal(detail.Usage.Monthly.Accrued) {
			t.Fatalf("unexpected GET %s after reset: %s (%v)", tc.name, getAfter.body, err)
		}

		var auditCount int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE action=$1`, tc.action).Scan(&auditCount); err != nil || auditCount < 1 {
			t.Fatalf("expected audit event %s: count=%d err=%v", tc.action, auditCount, err)
		}
	}

	var groupAuditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE action='budget_group.reset_spend' AND resource_id=$1`, groupID).Scan(&groupAuditCount); err != nil || groupAuditCount < 1 {
		t.Fatalf("expected audit event budget_group.reset_spend: count=%d err=%v", groupAuditCount, err)
	}
}

func isZeroDecimal(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	trimmed = strings.TrimLeft(trimmed, "0")
	if strings.HasPrefix(trimmed, ".") {
		trimmed = strings.TrimRight(trimmed[1:], "0")
	}
	return trimmed == ""
}
