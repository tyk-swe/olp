//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/notifications"
	notificationsadmin "github.com/tyk-swe/olp/internal/notifications/admin"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestBudgetThresholdNotificationsUseBudgetBasis(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer receiver.Close()
	destination := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'budget basis',$2,$3,$1,$4)`, destination, receiver.URL, fixture.projectID, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	type expectation struct {
		name, rule, window string
		amount, limit      int
	}
	var expected []expectation
	for _, kind := range []string{"api_key", "budget_group"} {
		for _, budget := range []struct {
			basis                            string
			cost, charge, increase, expected int
		}{{"", 80, 40, 0, 80}, {"cost", 80, 40, 5, 80}, {"cost", 80, 40, 20, 0}, {"charge", 40, 80, 0, 80}, {"charge", 80, 40, 0, 0}} {
			basis := budget.basis
			subject := uuid.NewString()
			policy := map[string]string{"daily_cost_limit": "100", "weekly_cost_limit": "100", "monthly_cost_limit": "100"}
			if basis != "" {
				policy["cost_basis"] = basis
			}
			raw, err := json.Marshal(policy)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "api_key" {
				_, err = pool.Exec(t.Context(), `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id)
     VALUES($1::uuid,$1::text,decode(repeat('00',32),'hex'),$1::text,$2,$3,$1::uuid,$4)`, subject, fixture.ownerID, raw, fixture.projectID)
			} else {
				_, err = pool.Exec(t.Context(), `INSERT INTO olp.budget_groups(id,name,project_id,etag,created_by,daily_cost_limit,weekly_cost_limit,monthly_cost_limit,cost_basis)
     VALUES($1::uuid,$1::text,$2,$1::uuid,$3,100,100,100,COALESCE(NULLIF($4,''),'cost'))`, subject, fixture.projectID, fixture.ownerID, basis)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, window := range []string{"day", "week", "month"} {
				table, owner := "olp.api_key_cost_windows", "api_key_id"
				if kind == "budget_group" {
					table, owner = "olp.budget_group_cost_windows", "budget_group_id"
				}
				if _, err := pool.Exec(t.Context(), `INSERT INTO `+table+`(`+owner+`,window_kind,window_id,accrued,charged,unpriced_attempts)
     SELECT $1::uuid,$2::text,current.window_id,$3::numeric,$4::numeric,0 FROM olp.budget_window($2,now()) current
     UNION ALL SELECT $1::uuid,$2::text,prior.window_id,95,95,0 FROM olp.budget_window($2,now()-$5::interval) prior`,
					subject, window, budget.cost, budget.charge, "1 "+window); err != nil {
					t.Fatal(err)
				}
				if budget.increase > 0 {
					increase := uuid.NewString()
					if _, err := pool.Exec(t.Context(), `INSERT INTO olp.budget_increases(id,owner_id,project_id,target,window_kind,window_id,amount,reason,starts_at,expires_at,window_ends_at,created_by,etag)
     SELECT $1::uuid,$2::uuid,$3,'{}'::jsonb,$4::text,current.window_id,$5,'budget basis',now()-interval '1 minute',current.end_at,current.end_at,$6,$1::uuid
     FROM olp.budget_window($4,now()) current`, increase, subject, fixture.projectID, window, budget.increase, fixture.ownerID); err != nil {
						t.Fatal(err)
					}
				}
				rule := uuid.NewString()
				if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,window_kind,threshold_percent,destination_id,etag,created_by)
     VALUES($1,'budget basis',$2,'budget.threshold',$3,$4,$5,75,$6,$1,$7)`, rule, fixture.projectID, kind, subject, window, destination, fixture.ownerID); err != nil {
					t.Fatal(err)
				}
				expected = append(expected, expectation{name: fmt.Sprintf("%s/%s/%s/cost%d/charge%d/increase%d", kind, basis, window, budget.cost, budget.charge, budget.increase),
					rule: rule, window: window, amount: budget.expected, limit: 100 + budget.increase})
			}
		}
	}
	deliverNotifications(t, pool, nil)
	for _, want := range expected {
		var amount, deliveries int
		var delivered bool
		if err := pool.QueryRow(t.Context(), `SELECT COALESCE(sum(d.accrued),0)::int,count(*)::int,
 COALESCE(bool_and(d.status='delivered' AND d.limit_amount=$3 AND d.window_id=(SELECT window_id FROM olp.budget_window($2,now()))),false)
 FROM olp.notification_deliveries d WHERE d.rule_id=$1`, want.rule, want.window, want.limit).Scan(&amount, &deliveries, &delivered); err != nil {
			t.Fatal(err)
		}
		if amount != want.amount || deliveries != min(want.amount, 1) || delivered != (want.amount != 0) {
			t.Errorf("%s amount=%d deliveries=%d delivered in current window with limit %d=%t, want amount=%d", want.name, amount, deliveries, want.limit, delivered, want.amount)
		}
	}
}

func TestSpendReportKeysAreScopedToEachRule(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	receiver, bodies := notificationReceiver(t)
	destination := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'reports',$2,$3,$1,$4)`, destination, receiver.URL, fixture.projectID, fixture.ownerID)
	for _, name := range []string{"first", "second"} {
		mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by,created_at)
 VALUES($1,$2,$3,'report.spend',$4,$1,$5,now()-interval '2 days')`, uuid.NewString(), name, fixture.projectID, destination, fixture.ownerID)
	}

	deliverNotifications(t, pool, nil)
	deliverNotifications(t, pool, nil)
	if len(bodies) != 2 {
		t.Fatalf("receiver got %d reports, want one per rule", len(bodies))
	}
	first, second := <-bodies, <-bodies
	if first.RuleID == second.RuleID || first.DedupKey == "" || second.DedupKey == "" || first.DedupKey == second.DedupKey {
		t.Errorf("expected distinct rules and report keys, got %s/%q and %s/%q", first.RuleID, first.DedupKey, second.RuleID, second.DedupKey)
	}

	mustExec(t, pool, `UPDATE olp.notification_deliveries SET status='failed',delivered_at=NULL,last_attempt_at=now()-interval '1 hour' WHERE rule_id=$1`, first.RuleID)
	deliverNotifications(t, pool, nil)
	if len(bodies) != 1 {
		t.Fatalf("receiver got %d additional reports, want only the retry", len(bodies))
	}
	if retry := <-bodies; retry.RuleID != first.RuleID || retry.DedupKey != first.DedupKey {
		t.Errorf("retry got %s/%q, want %s/%q", retry.RuleID, retry.DedupKey, first.RuleID, first.DedupKey)
	}
}

func TestSpendSpikeNotifications(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	receiver, bodies := notificationReceiver(t)
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.request_metadata_consumer_health(region,pending_events,lag_events,checked_at)
 VALUES('',0,0,now()) ON CONFLICT(region) DO UPDATE SET pending_events=0,lag_events=0,checked_at=now()`); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	yesterday := today.AddDate(0, 0, -1)
	seed := func(keyID string, day time.Time, cost string, unpriced int) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.attempt_usage_hourly
		(bucket,budget_bucket,route_slug,provider_id,upstream_model,operation,surface,api_key_id,
		request_count,provider_request_count,model_request_count,target_request_count,
		input_tokens,output_tokens,cached_input_tokens,media_units,estimated_cost,currency,
		request_unpriced_count,provider_unpriced_count,model_unpriced_count,target_unpriced_count,
		request_incomplete_count,provider_incomplete_count,model_incomplete_count,target_incomplete_count)
		VALUES($1,$1,'spike',$2,$3,'generation','openai',$4,2,2,2,2,0,0,0,0,$5::numeric,'USD',$6,$6,$6,$6,0,0,0,0)`,
			day.Add(time.Hour), fixture.providerID, vendor.Model, keyID, cost, unpriced); err != nil {
			t.Fatal(err)
		}
	}
	history := func(keyID, baselineCost string, baselineDays int, yesterdayCost string, yesterdayUnpriced int) {
		for i := 1; i <= baselineDays; i++ {
			seed(keyID, yesterday.AddDate(0, 0, -i), baselineCost, 0)
		}
		seed(keyID, yesterday, yesterdayCost, yesterdayUnpriced)
	}
	spikeRule := func(projectID string) string {
		t.Helper()
		destination, rule := uuid.NewString(), uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1::uuid,$1::text,$2,$3,$1::uuid,$4)`, destination, receiver.URL, projectID, fixture.ownerID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by,created_at)
 VALUES($1::uuid,$1::text,$2,'spend.spike',$3,$1::uuid,$4,$5)`, rule, projectID, destination, fixture.ownerID, today.AddDate(0, 0, -60)); err != nil {
			t.Fatal(err)
		}
		return rule
	}
	extraProject := func() (string, string) {
		t.Helper()
		projectID, keyID := uuid.NewString(), uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1::uuid,$1::text,$1::uuid,$2)`,
			projectID, fixture.ownerID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id)
 VALUES($1::uuid,$1::text,decode(repeat('00',32),'hex'),'spike',$2,'{}',$1::uuid,$3)`, keyID, fixture.ownerID, projectID); err != nil {
			t.Fatal(err)
		}
		return projectID, keyID
	}

	fired := spikeRule(fixture.projectID)
	sameDay := spikeRule(fixture.projectID)
	history(fixture.keyID, "20", 7, "150", 0)
	gapDay := yesterday.AddDate(0, 0, -8)
	seed(fixture.keyID, gapDay, "2000", 0)
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.request_metadata_ingestion_gaps(id,gateway_instance,event_count,reason,first_observed_at,last_observed_at)
 VALUES($1,'spike',1,'spike',$2,$2)`, uuid.NewString(), gapDay.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	quietProject, quietKey := extraProject()
	quiet := spikeRule(quietProject)
	history(quietKey, "20", 7, "22", 0)

	shortProject, shortKey := extraProject()
	shortHistory := spikeRule(shortProject)
	history(shortKey, "20", 3, "150", 0)

	unpricedProject, unpricedKey := extraProject()
	unpriced := spikeRule(unpricedProject)
	history(unpricedKey, "20", 7, "150", 1)

	smallProject, smallKey := extraProject()
	smallChange := spikeRule(smallProject)
	history(smallKey, "2", 7, "4", 0)

	deliverNotifications(t, pool, nil)
	deliverNotifications(t, pool, nil)

	for rule, want := range map[string]int{fired: 1, sameDay: 1, quiet: 0, shortHistory: 0, unpriced: 0, smallChange: 0} {
		var deliveries int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.notification_deliveries WHERE rule_id=$1`, rule).Scan(&deliveries); err != nil {
			t.Fatal(err)
		}
		if deliveries != want {
			t.Errorf("rule %s queued %d deliveries, want %d", rule, deliveries, want)
		}
	}
	var status, usagePath string
	var daysUsed int
	var amountsMatch bool
	if err := pool.QueryRow(t.Context(), `SELECT status,payload->>'usage_path',(payload->>'baseline_days_used')::int,
 (payload->>'actual_spend')::numeric=150 AND (payload->>'baseline_spend')::numeric=20 AND (payload->>'increase_percent')::numeric=650
 FROM olp.notification_deliveries WHERE rule_id=$1`, fired).Scan(&status, &usagePath, &daysUsed, &amountsMatch); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" || !amountsMatch || daysUsed != 7 {
		t.Errorf("spike delivery status=%s amounts match=%t days=%d, want delivered 150 over 20 (650%%, 7 days)",
			status, amountsMatch, daysUsed)
	}
	if !strings.Contains(usagePath, "project_id="+fixture.projectID) || !strings.Contains(usagePath, yesterday.Format("2006-01-02")) {
		t.Errorf("usage path %q does not link the fired project and day", usagePath)
	}
	var dedupKeys int
	if err := pool.QueryRow(t.Context(), `SELECT count(DISTINCT dedup_key) FROM olp.notification_deliveries WHERE rule_id=ANY($1::uuid[])`,
		[]string{fired, sameDay}).Scan(&dedupKeys); err != nil {
		t.Fatal(err)
	}
	if dedupKeys != 2 {
		t.Errorf("two rules alerting on one project and day share a deduplication key, want one key per rule")
	}
	if got, want := received(bodies), []string{"spend.spike resolved=false", "spend.spike resolved=false"}; !slices.Equal(got, want) {
		t.Errorf("receiver got %v, want %v", got, want)
	}
}

func TestKeyReminderRestoredScheduleRetries(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	requests := make(chan struct{}, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		if len(requests) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	destinationID, ruleID := uuid.NewString(), uuid.NewString()
	due := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	if _, err := pool.Exec(t.Context(), `UPDATE olp.api_keys SET expires_at=$2 WHERE id=$1`, fixture.keyID, due); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by) VALUES($1,'restored schedule',$2,$3,$1,$4)`, destinationID, receiver.URL, fixture.projectID, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,destination_id,etag,created_by) VALUES($1,'restored schedule',$2,'key.expiring','api_key',$3,$4,$1,$5)`, ruleID, fixture.projectID, fixture.keyID, destinationID, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	pass := func() {
		t.Helper()
		var before int64
		if err := pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT successes_total FROM olp.worker_task_health WHERE task='notification_delivery'),0)`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			notifications.RunDelivery(ctx, notifications.DeliveryConfig{Pool: pool, NewID: uuid.NewString, Now: time.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sender: notifications.NewSender(egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}})})
		}()
		defer func() { cancel(); <-done }()
		harness.Eventually(t, "reminder pass", 5*time.Second, func() (bool, string) {
			var successes int64
			if err := pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT successes_total FROM olp.worker_task_health WHERE task='notification_delivery'),0)`).Scan(&successes); err != nil {
				t.Fatal(err)
			}
			return successes > before, fmt.Sprintf("successes=%d before=%d", successes, before)
		})
	}
	assertDelivery := func(want string, attempts int) (string, time.Time) {
		t.Helper()
		var id, status string
		var got int
		var at time.Time
		if err := pool.QueryRow(t.Context(), `SELECT id::text,status,attempts,last_attempt_at FROM olp.notification_deliveries WHERE rule_id=$1 AND due_at=$2`, ruleID, due).Scan(&id, &status, &got, &at); err != nil {
			t.Fatal(err)
		}
		if status != want || got != attempts {
			t.Fatalf("restored reminder status=%s attempts=%d, want %s/%d", status, got, want, attempts)
		}
		return id, at
	}
	setDue := func(at time.Time) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `UPDATE olp.api_keys SET expires_at=$2 WHERE id=$1`, fixture.keyID, at); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	id, attemptAt := assertDelivery("failed", 1)
	setDue(due.Add(48 * time.Hour))
	pass()
	assertDelivery("cancelled", 1)
	setDue(due)
	pass()
	restoredID, restoredAt := assertDelivery("pending", 1)
	if restoredID != id || !restoredAt.Equal(attemptAt) || len(requests) != 1 {
		t.Fatal("restoring the schedule reset identity, retry history or backoff")
	}
	if _, err := pool.Exec(t.Context(), `UPDATE olp.notification_deliveries SET last_attempt_at=now()-interval '2 minutes' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	pass()
	assertDelivery("delivered", 2)
	setDue(due.Add(48 * time.Hour))
	pass()
	setDue(due)
	pass()
	assertDelivery("delivered", 2)
	if len(requests) != 2 {
		t.Fatalf("sent %d attempts, want one failure and one successful delivery", len(requests))
	}
}

func deliverNotifications(t *testing.T, pool *pgxpool.Pool, circuits *fleet.State) {
	t.Helper()
	deliverNotificationsAt(t, pool, circuits, time.Now)
}

func deliverNotificationsAt(t *testing.T, pool *pgxpool.Pool, circuits *fleet.State, now func() time.Time) {
	t.Helper()
	reference, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	const progressSQL = `SELECT COALESCE(max(successes_total),0),COALESCE(max(failures_total),0) FROM olp.worker_task_health WHERE task='notification_delivery'`
	var before, failures int64
	if err := pool.QueryRow(t.Context(), progressSQL).Scan(&before, &failures); err != nil {
		t.Fatal(err)
	}
	keys, installation := notificationKeys(t, pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		notifications.RunDelivery(ctx, notifications.DeliveryConfig{Pool: pool, NewID: uuid.NewString, Now: now, Fleet: circuits, Keys: keys, Installation: installation, Catalog: reference,
			Log:    slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
			Sender: notifications.NewSender(egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}})})
	}()
	defer func() { cancel(); <-done }()
	harness.Eventually(t, "notification worker pass", 5*time.Second, func() (bool, string) {
		var successes, failed int64
		if err := pool.QueryRow(t.Context(), progressSQL).Scan(&successes, &failed); err != nil {
			t.Fatal(err)
		}
		if failed > failures {
			t.Fatal("notification worker pass failed")
		}
		return successes > before, fmt.Sprintf("successes=%d before=%d", successes, before)
	})
}

type notificationBody struct {
	Event       string `json:"event"`
	Resolved    bool   `json:"resolved"`
	APIKeyID    string `json:"api_key_id"`
	RuleID      string `json:"rule_id"`
	DedupKey    string `json:"dedup_key"`
	RuleName    string `json:"rule_name"`
	Subject     string `json:"subject"`
	IncidentKey string `json:"incident_key"`
}

func notificationReceiver(t *testing.T) (*httptest.Server, <-chan notificationBody) {
	t.Helper()
	bodies := make(chan notificationBody, 16)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body notificationBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bodies <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(receiver.Close)
	return receiver, bodies
}

func received(bodies <-chan notificationBody) []string {
	return slices.Sorted(func(yield func(string) bool) {
		for range len(bodies) {
			body := <-bodies
			if !yield(fmt.Sprintf("%s resolved=%t", body.Event, body.Resolved)) {
				return
			}
		}
	})
}

func TestKeyExpiryReminderIsDelivered(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	receiver, bodies := notificationReceiver(t)
	destination, rule := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(t.Context(), `UPDATE olp.api_keys SET expires_at=now()+interval '1 hour' WHERE id=$1`, f.keyID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'key expiry',$2,$3,$1,$4)`, destination, receiver.URL, f.projectID, f.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,destination_id,etag,created_by)
 VALUES($1,'key expiry',$2,'key.expiring','api_key',$3,$4,$1,$5)`, rule, f.projectID, f.keyID, destination, f.ownerID); err != nil {
		t.Fatal(err)
	}
	deliverNotifications(t, pool, nil)
	if len(bodies) != 1 {
		t.Fatalf("receiver got %d deliveries, want 1", len(bodies))
	}
	if body := <-bodies; body.Event != "key.expiring" || body.APIKeyID != f.keyID {
		t.Errorf("delivered body = %+v, want key.expiring for key %s", body, f.keyID)
	}
	var status, reason string
	if err := pool.QueryRow(t.Context(), `SELECT status,reason FROM olp.notification_deliveries WHERE rule_id=$1 AND api_key_id=$2`, rule, f.keyID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" || reason != "expiry" {
		t.Errorf("delivery status=%s reason=%s, want delivered expiry", status, reason)
	}
	listed := notificationManagement(t, pool, f).call(t, "GET", "/api/v1/notifications/deliveries?rule_id="+rule, "", "")
	var page struct {
		Items []struct {
			Event string `json:"event"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listed.body, &page); err != nil || len(page.Items) != 1 || page.Items[0].Event != "key.expiring" {
		t.Errorf("deliveries API answered %d %s, want one key.expiring delivery", listed.status, listed.body)
	}
}

func TestModelRetirementUsesConfiguredVendor(t *testing.T) {
	t.Parallel()
	reference, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	vendorID, model := retiringCompatibleModel(t, reference)
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	receiver, bodies := notificationReceiver(t)
	revision, route, target, destination := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		VALUES($1,$2,1,'retiring',jsonb_build_object('options',jsonb_build_object('vendor_id',$3::text)),'[]','[]',$1,$4)`,
		revision, f.providerID, vendorID, f.ownerID)
	mustExec(t, pool, `UPDATE olp.providers SET state='active',active_revision=1,active_revision_id=$2 WHERE id=$1`, f.providerID, revision)
	mustExec(t, pool, `INSERT INTO olp.routes(id,slug,created_by,latest_revision,latest_revision_id,state,etag,project_id)
		VALUES($1,'retiring',$2,1,$3,'active',$1,$4)`, route, f.ownerID, target, f.projectID)
	mustExec(t, pool, `INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity)
		VALUES($1,$2,1,'retiring','[]',1000,1,jsonb_build_array(jsonb_build_object('provider_id',$3::uuid,'provider_model',$4::text)),uuidv7(),$5,'{}','{"mode":"strict"}')`,
		target, route, f.providerID, model, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,etag,created_by)
		VALUES($1,'retirement',$2,$1,$3)`, destination, receiver.URL, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,event,configuration,destination_id,etag,created_by)
		VALUES($1,'retirement','model.retirement','{"lead_days":366}',$2,$1,$3)`, uuid.NewString(), destination, f.ownerID)
	deliverNotifications(t, pool, nil)
	if got := received(bodies); !slices.Equal(got, []string{"model.retirement resolved=false"}) {
		t.Fatalf("received %v, want one retirement alert for the configured vendor", got)
	}
}

func retiringCompatibleModel(t *testing.T, reference *catalog.Signed) (string, string) {
	t.Helper()
	through := time.Now().UTC().AddDate(0, 0, 366)
	for _, v := range reference.Catalog.Vendors {
		if kind, ok := vendors.Kind(v.ID); !ok || kind != "openai_compatible" || v.ID == vendors.DefaultFor(kind) {
			continue
		}
		for _, m := range v.Models {
			if m.Lifecycle != nil && m.Lifecycle.RetiresAt != nil && !m.Lifecycle.RetiresAt.Time().After(through) {
				return v.ID, m.ID
			}
		}
	}
	t.Skip("no compatible vendor retirement in the bundled catalog within the alert window")
	return "", ""
}

func notificationManagement(t *testing.T, pool *pgxpool.Pool, f usageFixture) *managementClient {
	t.Helper()
	return notificationManagementAs(t, pool, f.ownerID)
}

func notificationManagementAs(t *testing.T, pool *pgxpool.Pool, userID string) *managementClient {
	t.Helper()
	return notificationManagementWithPolicy(t, pool, userID, egress.Policy{})
}

func notificationManagementWithPolicy(t *testing.T, pool *pgxpool.Pool, userID string, policy egress.Policy) *managementClient {
	t.Helper()
	return notificationManagementWithSender(t, pool, userID, policy, notifications.NewSender(policy))
}

func notificationManagementWithSender(t *testing.T, pool *pgxpool.Pool, userID string, policy egress.Policy, sender *notifications.Sender) *managementClient {
	t.Helper()
	return managementHTTPAs(t, pool, userID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		notificationsadmin.NewAPIWithSender(server, policy, sender, security.store).Register(mux)
	})
}

func TestNotificationDestinationAndRuleLifecycle(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	client := notificationManagement(t, pool, newUsageFixture(t, pool))
	type resource struct {
		ID               string          `json:"id"`
		Name             string          `json:"name"`
		SecretConfigured bool            `json:"secret_configured"`
		Configuration    json.RawMessage `json:"configuration"`
	}
	decode := func(result apiResult) resource {
		t.Helper()
		var r resource
		if err := json.Unmarshal(result.body, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	const destinationKey = "notification-destination-create"
	const destinationBody = `{"name":"ops","url":"https://hooks.example.com/olp","secret":"signing-key"}`
	created := expectStatus(t, "create destination", client.call(t, "POST", "/api/v1/notifications/destinations", "", destinationBody, destinationKey), http.StatusCreated)
	destination := decode(created)
	path := "/api/v1/notifications/destinations/" + destination.ID
	conflict := client.call(t, "POST", "/api/v1/notifications/destinations", "", `{"name":"changed","url":"https://hooks.example.com/olp","secret":"signing-key"}`, destinationKey)
	var conflictProblem struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(conflict.body, &conflictProblem); err != nil || conflict.status != http.StatusConflict || !strings.HasSuffix(conflictProblem.Type, "/idempotency_conflict") {
		t.Fatalf("create destination with changed name answered %d %s, want 409 idempotency_conflict (%v)", conflict.status, conflict.body, err)
	}
	replayed := expectStatus(t, "retry destination creation", client.call(t, "POST", "/api/v1/notifications/destinations", "", destinationBody, destinationKey), http.StatusCreated)
	if replay := decode(replayed); replay.ID != destination.ID || replayed.etag != created.etag {
		t.Fatalf("retried destination id=%q etag=%q, want id=%q etag=%q", replay.ID, replayed.etag, destination.ID, created.etag)
	}
	listed := expectStatus(t, "list after changed-name conflict", client.call(t, "GET", "/api/v1/notifications/destinations", "", ""), http.StatusOK)
	var page struct {
		Items []resource `json:"items"`
	}
	if err := json.Unmarshal(listed.body, &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != destination.ID || page.Items[0].Name != "ops" {
		t.Fatalf("destinations after changed-name conflict = %s (%v), want only original destination %q named ops", listed.body, err, destination.ID)
	}
	fetched := expectStatus(t, "get destination", client.call(t, "GET", path, "", ""), http.StatusOK)
	if fetched.etag == "" || fetched.etag != created.etag || decode(fetched).Name != "ops" || !decode(fetched).SecretConfigured || strings.Contains(string(fetched.body), "signing-key") {
		t.Fatalf("get destination etag=%q created etag=%q body=%s", fetched.etag, created.etag, fetched.body)
	}
	expectStatus(t, "patch with stale If-Match", client.call(t, "PATCH", path, `"stale"`, `{"name":"renamed"}`), http.StatusPreconditionFailed)
	moved := expectStatus(t, "move signed destination preserving its secret", client.call(t, "PATCH", path, fetched.etag, `{"url":"https://other.example.com/olp"}`), http.StatusOK)
	if !decode(moved).SecretConfigured {
		t.Fatalf("moving destination dropped stored secret: %s", moved.body)
	}
	fetched = expectStatus(t, "restore destination url", client.call(t, "PATCH", path, moved.etag, `{"url":"https://hooks.example.com/olp"}`), http.StatusOK)
	slack := decode(expectStatus(t, "create disabled slack destination", client.call(t, "POST", "/api/v1/notifications/destinations", "", `{"name":"chat","type":"slack","url":"https://hooks.slack.com","enabled":false}`), http.StatusCreated))
	slackPath := "/api/v1/notifications/destinations/" + slack.ID
	slackETag := expectStatus(t, "get slack destination", client.call(t, "GET", slackPath, "", ""), http.StatusOK).etag
	unsigned := decode(expectStatus(t, "create unsigned webhook destination", client.call(t, "POST", "/api/v1/notifications/destinations", "", `{"name":"plain","url":"https://hooks.example.com/plain"}`), http.StatusCreated))
	unsignedPath := "/api/v1/notifications/destinations/" + unsigned.ID
	unsignedETag := expectStatus(t, "get unsigned destination", client.call(t, "GET", unsignedPath, "", ""), http.StatusOK).etag
	for _, rejected := range []struct {
		step, method, path, ifMatch, body, field, message string
	}{
		{"create with non-object configuration", "POST", "/api/v1/notifications/destinations", "", `{"name":"bad","url":"nope","configuration":"x"}`, "configuration", "Use a configuration object."},
		{"create with non-object credential", "POST", "/api/v1/notifications/destinations", "", `{"name":"bad","type":"slack","url":"nope","secret":"s"}`, "secret", "Use the channel credential object or null."},
		{"patch with non-object configuration", "PATCH", path, fetched.etag, `{"configuration":[]}`, "configuration", "Use a configuration object."},
		{"patch with non-object credential", "PATCH", slackPath, slackETag, `{"url":"nope","secret":"s"}`, "secret", "Use the channel credential object or null."},
		{"patch blank name before malformed url", "PATCH", path, fetched.etag, `{"name":" ","url":5}`, "name", "Use 1–100 characters."},
		{"patch configuration before malformed enabled", "PATCH", path, fetched.etag, `{"enabled":"x","configuration":"y"}`, "configuration", "Use a configuration object."},
		{"patch null type", "PATCH", path, fetched.etag, `{"type":null}`, "type", "The destination type cannot be changed."},
		{"patch unsigned webhook to a malformed url", "PATCH", unsignedPath, unsignedETag, `{"url":"nope"}`, "destination", "The destination, configuration or secret is invalid."},
	} {
		got := expectStatus(t, rejected.step, client.call(t, rejected.method, rejected.path, rejected.ifMatch, rejected.body), http.StatusUnprocessableEntity)
		var rejection struct {
			Errors map[string][]struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		err := json.Unmarshal(got.body, &rejection)
		if err != nil || len(rejection.Errors) != 1 || len(rejection.Errors[rejected.field]) != 1 || rejection.Errors[rejected.field][0].Message != rejected.message {
			t.Errorf("%s: problem = %s, want %s: %s (%v)", rejected.step, got.body, rejected.field, rejected.message, err)
		}
	}
	renamed := expectStatus(t, "rename destination", client.call(t, "PATCH", path, fetched.etag, `{"name":"renamed"}`), http.StatusOK)
	if got := decode(expectStatus(t, "get renamed destination", client.call(t, "GET", path, "", ""), http.StatusOK)); renamed.etag == fetched.etag || got.Name != "renamed" || !got.SecretConfigured {
		t.Fatalf("renamed destination etag=%q (was %q) body=%+v", renamed.etag, fetched.etag, got)
	}
	rule := expectStatus(t, "create rule", client.call(t, "POST", "/api/v1/notifications/rules", "",
		`{"name":"stale workers","event":"worker.stale","destination_id":"`+destination.ID+`","configuration":{"cooldown_seconds":600}}`), http.StatusCreated)
	var configuration map[string]any
	if err := json.Unmarshal(decode(rule).Configuration, &configuration); err != nil || configuration["cooldown_seconds"] != float64(600) {
		t.Fatalf("rule configuration = %s (%v)", rule.body, err)
	}
	expectStatus(t, "delete destination in use", client.call(t, "DELETE", path, renamed.etag, ""), http.StatusConflict)
	expectStatus(t, "delete rule", client.call(t, "DELETE", "/api/v1/notifications/rules/"+decode(rule).ID, rule.etag, ""), http.StatusNoContent)
	expectStatus(t, "delete destination", client.call(t, "DELETE", path, renamed.etag, ""), http.StatusNoContent)
	expectStatus(t, "get deleted destination", client.call(t, "GET", path, "", ""), http.StatusNotFound)
}

func TestNotificationRuleReferencesMatchRuleScope(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	client := notificationManagement(t, pool, f)
	projectDestination, installationDestination := uuid.NewString(), uuid.NewString()
	installationKey, projectGroup := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES ($1,'project webhook','https://hooks.example.com/project',$3,$1,$4),
        ($2,'installation webhook','https://hooks.example.com/installation',NULL,$2,$4)`,
		projectDestination, installationDestination, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag)
 VALUES ($1::uuid,$1::text,decode(repeat('00',32),'hex'),'Installation key',$2,'{}',$1::uuid)`, installationKey, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.budget_groups(id,name,project_id,etag,created_by,daily_cost_limit)
 VALUES ($1,'Project budget',$2,$1,$3,100)`, projectGroup, f.projectID, f.ownerID)

	const rulesPath = "/api/v1/notifications/rules"
	projectRule := expectStatus(t, "create rule with project references", client.call(t, http.MethodPost, rulesPath, "",
		fmt.Sprintf(`{"name":"Project budget","project_id":%q,"event":"budget.threshold","subject_kind":"api_key","subject_id":%q,"window_kind":"day","threshold_percent":75,"destination_id":%q}`,
			f.projectID, f.keyID, projectDestination)), http.StatusCreated)
	expectStatus(t, "create rule with installation references", client.call(t, http.MethodPost, rulesPath, "",
		fmt.Sprintf(`{"name":"Installation key expiry","event":"key.expiring","subject_kind":"api_key","subject_id":%q,"destination_id":%q}`,
			installationKey, installationDestination)), http.StatusCreated)
	updated := expectStatus(t, "switch to a budget group in the same project", client.call(t, http.MethodPatch, projectRule.location, projectRule.etag,
		fmt.Sprintf(`{"subject_kind":"budget_group","subject_id":%q}`, projectGroup)), http.StatusOK)

	for _, ref := range []struct{ field, patch, detail string }{
		{"subject_id", fmt.Sprintf(`{"subject_kind":"api_key","subject_id":%q}`, installationKey), "The alert subject does not exist in the rule's scope."},
		{"destination_id", fmt.Sprintf(`{"destination_id":%q}`, installationDestination), "The notification destination does not exist in the rule's scope."},
	} {
		result := expectStatus(t, "reject installation reference on a project rule", client.call(t, http.MethodPatch, projectRule.location, updated.etag, ref.patch),
			http.StatusUnprocessableEntity)
		var problem struct {
			Detail string                     `json:"detail"`
			Errors map[string]json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(result.body, &problem); err != nil || problem.Detail != ref.detail || len(problem.Errors) != 1 || problem.Errors[ref.field] == nil {
			t.Errorf("validation for %s = %s (%v), want %q", ref.field, result.body, err, ref.detail)
		}
	}
}

func TestNotificationRetryPreservesBudgetSubject(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"subject", "kind", "window", "name"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			pool, _ := harness.Database(t)
			f := newUsageFixture(t, pool)
			nextKey := uuid.NewString()
			f.addKey(t, nextKey)
			payloads := make(chan map[string]any, 4)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				payloads <- body
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer receiver.Close()
			destination, rule := uuid.NewString(), uuid.NewString()
			for _, s := range []struct {
				sql  string
				args []any
			}{
				{`UPDATE olp.api_keys SET policy='{"daily_cost_limit":"100"}' WHERE id=$1`, []any{f.keyID}},
				{`INSERT INTO olp.api_key_cost_windows(api_key_id,window_kind,window_id,accrued,unpriced_attempts) SELECT $1,'day',window_id,80,0 FROM olp.budget_window('day',now())`, []any{f.keyID}},
				{`INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by) VALUES($1,'retry',$2,$3,$1,$4)`, []any{destination, receiver.URL, f.projectID, f.ownerID}},
				{`INSERT INTO olp.notification_rules(id,name,project_id,event,subject_kind,subject_id,window_kind,threshold_percent,destination_id,etag,created_by) VALUES($1,'retry',$2,'budget.threshold','api_key',$3,'day',75,$4,$1,$5)`, []any{rule, f.projectID, f.keyID, destination, f.ownerID}},
			} {
				if _, err := pool.Exec(t.Context(), s.sql, s.args...); err != nil {
					t.Fatal(err)
				}
			}
			policy := egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
			run := func() {
				var prior int64
				if err := pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT successes_total FROM olp.worker_task_health WHERE task='notification_delivery'),0)`).Scan(&prior); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					notifications.RunDelivery(ctx, notifications.DeliveryConfig{Pool: pool, NewID: uuid.NewString, Now: time.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sender: notifications.NewSender(policy)})
				}()
				defer func() { cancel(); <-done }()
				harness.Eventually(t, "delivery pass", 5*time.Second, func() (bool, string) {
					var success bool
					if err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM olp.worker_task_health WHERE task='notification_delivery' AND successes_total>$1)`, prior).Scan(&success); err != nil {
						t.Fatal(err)
					}
					return success, "notification delivery worker has not finished a pass"
				})
			}
			run()
			var first map[string]any
			select {
			case first = <-payloads:
			case <-time.After(5 * time.Second):
				t.Fatal("first delivery absent")
			}
			if first["subject_id"] != f.keyID {
				t.Fatalf("first subject=%v", first)
			}
			client := notificationManagementWithPolicy(t, pool, f.ownerID, policy)
			patch := map[string]string{"subject_id": nextKey}
			switch change {
			case "kind":
				group := uuid.NewString()
				if _, err := pool.Exec(t.Context(), `INSERT INTO olp.budget_groups(id,name,project_id,etag,created_by,daily_cost_limit) VALUES($1,'new group',$2,$1,$3,100)`, group, f.projectID, f.ownerID); err != nil {
					t.Fatal(err)
				}
				patch = map[string]string{"subject_kind": "budget_group", "subject_id": group}
			case "window":
				patch = map[string]string{"window_kind": "month"}
			case "name":
				patch = map[string]string{"name": "renamed"}
			}
			patchBody, err := json.Marshal(patch)
			if err != nil {
				t.Fatal(err)
			}
			expectStatus(t, "PATCH notification rule", client.call(t, http.MethodPatch, "/api/v1/notifications/rules/"+rule, `"`+rule+`"`, string(patchBody)), http.StatusOK)
			if _, err := pool.Exec(t.Context(), `UPDATE olp.notification_deliveries SET last_attempt_at=now()-interval '2 minutes' WHERE rule_id=$1`, rule); err != nil {
				t.Fatal(err)
			}
			run()
			select {
			case second := <-payloads:
				t.Logf("PATCH returned200, same delivery=%t first subject=%v retry subject=%v accrued=%v", first["delivery_id"] == second["delivery_id"], first["subject_id"], second["subject_id"], second["accrued"])
				if second["subject_id"] != first["subject_id"] || second["subject_kind"] != first["subject_kind"] || second["window_kind"] != first["window_kind"] || second["window_id"] != first["window_id"] || second["accrued"] != first["accrued"] || second["limit"] != first["limit"] || second["delivery_id"] != first["delivery_id"] {
					t.Fatalf("retry reassigned original budget evidence to another subject: first=%v retry=%v", first, second)
				}
			default:
				t.Fatal("original failed alert was not retried")
			}
		})
	}
}

type signalSQLTracer struct {
	stateReads      atomic.Int64
	stateWrites     atomic.Int64
	deliveryInserts atomic.Int64
}

func (s *signalSQLTracer) reset() {
	s.stateReads.Store(0)
	s.stateWrites.Store(0)
	s.deliveryInserts.Store(0)
}

func (s *signalSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := data.SQL
	switch {
	case strings.Contains(sql, "INSERT INTO olp.notification_signal_states"),
		strings.Contains(sql, "UPDATE olp.notification_signal_states"):
		s.stateWrites.Add(1)
	case strings.Contains(sql, "FROM olp.notification_signal_states") && !strings.Contains(sql, "SELECT EXISTS"):
		s.stateReads.Add(1)
	case strings.Contains(sql, "INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key"):
		s.deliveryInserts.Add(1)
	}
	return ctx
}

func (s *signalSQLTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestBatchSignalClaimsConstantQueriesAndTransitions(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	destination, rule := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
	 VALUES($1,'batch-signal',$2,$3,$1,$4)`, destination, receiver.URL, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by,configuration)
	 VALUES($1,'batch-budget-exhausted',$2,'budget.exhausted',$3,$1,$4,'{"cooldown_seconds":3600}')`,
		rule, f.projectID, destination, f.ownerID)

	const numKeys = 50
	keyIDs := make([]string, numKeys)
	for i := range numKeys {
		keyID := uuid.NewString()
		keyIDs[i] = keyID
		mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id)
		 VALUES($1::uuid,$1::text,decode(repeat('00',32),'hex'),$2,$3,'{"daily_cost_limit":"100"}',$1::uuid,$4)`,
			keyID, fmt.Sprintf("batch-key-%02d", i), f.ownerID, f.projectID)
		mustExec(t, pool, `INSERT INTO olp.api_key_cost_windows(api_key_id,window_kind,window_id,accrued,charged,unpriced_attempts)
		 SELECT $1::uuid,'day',window_id,50,50,0 FROM olp.budget_window('day',now())`, keyID)
	}

	tracer := &signalSQLTracer{}
	cfg := pool.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tracedPool.Close()

	// Pass 1: 50 quiet subjects -> 1 state read, 0 state writes, 0 delivery inserts.
	tracer.reset()
	deliverNotifications(t, tracedPool, nil)
	if r, w, d := tracer.stateReads.Load(), tracer.stateWrites.Load(), tracer.deliveryInserts.Load(); r != 1 || w != 0 || d != 0 {
		t.Fatalf("quiet pass queries=(reads=%d, stateWrites=%d, deliveryInserts=%d), want (1, 0, 0)", r, w, d)
	}
	var stateRows int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.notification_signal_states WHERE rule_id=$1`, rule).Scan(&stateRows); err != nil || stateRows != 0 {
		t.Fatalf("quiet pass state rows=%d (%v), want 0", stateRows, err)
	}

	// Pass 2: 10 subjects breach -> 1 state read, 1 bulk state upsert, 1 bulk delivery insert.
	mustExec(t, pool, `UPDATE olp.api_key_cost_windows SET accrued=100 WHERE api_key_id=ANY($1::uuid[])`, keyIDs[:10])
	tracer.reset()
	deliverNotifications(t, tracedPool, nil)
	if r, w, d := tracer.stateReads.Load(), tracer.stateWrites.Load(), tracer.deliveryInserts.Load(); r != 1 || w != 1 || d != 1 {
		t.Fatalf("trigger pass queries=(reads=%d, stateWrites=%d, deliveryInserts=%d), want (1, 1, 1)", r, w, d)
	}

	// Pass 3: steady state with 10 active (within cooldown) + 40 healthy -> 1 read, 0 writes.
	tracer.reset()
	deliverNotifications(t, tracedPool, nil)
	if r, w, d := tracer.stateReads.Load(), tracer.stateWrites.Load(), tracer.deliveryInserts.Load(); r != 1 || w != 0 || d != 0 {
		t.Fatalf("steady active pass queries=(reads=%d, stateWrites=%d, deliveryInserts=%d), want (1, 0, 0)", r, w, d)
	}

	// Pass 4: 3 recover in-scope (0..2), 2 recover via recoversMissing (3..4 revoked), 5 newly breach (10..14).
	mustExec(t, pool, `UPDATE olp.api_key_cost_windows SET accrued=50 WHERE api_key_id=ANY($1::uuid[])`, keyIDs[:3])
	mustExec(t, pool, `UPDATE olp.api_keys SET revoked_at=now() WHERE id=ANY($1::uuid[])`, keyIDs[3:5])
	mustExec(t, pool, `UPDATE olp.api_key_cost_windows SET accrued=100 WHERE api_key_id=ANY($1::uuid[])`, keyIDs[10:15])
	tracer.reset()
	deliverNotifications(t, tracedPool, nil)
	if r, w, d := tracer.stateReads.Load(), tracer.stateWrites.Load(), tracer.deliveryInserts.Load(); r != 1 || w != 1 || d != 1 {
		t.Fatalf("mixed pass queries=(reads=%d, stateWrites=%d, deliveryInserts=%d), want (1, 1, 1)", r, w, d)
	}

	var activeCount, inactiveCount, unresolvedDeliveries, resolvedDeliveries int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE active), count(*) FILTER (WHERE NOT active)
	 FROM olp.notification_signal_states WHERE rule_id=$1`, rule).Scan(&activeCount, &inactiveCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 10 || inactiveCount != 5 {
		t.Fatalf("signal states active=%d inactive=%d, want active=10 inactive=5", activeCount, inactiveCount)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE NOT resolved), count(*) FILTER (WHERE resolved)
	 FROM olp.notification_deliveries WHERE rule_id=$1`, rule).Scan(&unresolvedDeliveries, &resolvedDeliveries); err != nil {
		t.Fatal(err)
	}
	if unresolvedDeliveries != 15 || resolvedDeliveries != 5 {
		t.Fatalf("deliveries unresolved=%d resolved=%d, want unresolved=15 resolved=5", unresolvedDeliveries, resolvedDeliveries)
	}
}

func runSingleNotificationPass(t *testing.T, pool *pgxpool.Pool, cfg notifications.DeliveryConfig) time.Duration {
	t.Helper()
	const progressSQL = `SELECT COALESCE(max(successes_total),0),COALESCE(max(failures_total),0) FROM olp.worker_task_health WHERE task='notification_delivery'`
	var before, failures int64
	if err := pool.QueryRow(t.Context(), progressSQL).Scan(&before, &failures); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		notifications.RunDelivery(ctx, cfg)
	}()
	defer func() { cancel(); <-done }()
	harness.Eventually(t, "notification delivery pass", 15*time.Second, func() (bool, string) {
		var successes, failed int64
		if err := pool.QueryRow(t.Context(), progressSQL).Scan(&successes, &failed); err != nil {
			t.Fatal(err)
		}
		if failed > failures {
			t.Fatal("notification worker pass failed")
		}
		return successes > before, fmt.Sprintf("successes=%d before=%d", successes, before)
	})
	elapsed := time.Since(start)
	cancel()
	<-done
	return elapsed
}

func TestNotificationWorkerPoolPreventsHeadOfLineBlocking(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	const (
		slowCount    = 8
		healthyCount = 64
		slowTimeout  = 1200 * time.Millisecond
	)

	var healthyDone atomic.Int64
	allHealthyDone := make(chan struct{})
	var healthyCloseOnce sync.Once
	var slowInFlight atomic.Int64
	allSlowStarted := make(chan struct{})
	var slowStartOnce sync.Once

	healthyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		if healthyDone.Add(1) == healthyCount {
			healthyCloseOnce.Do(func() { close(allHealthyDone) })
		}
	}))
	defer healthyServer.Close()

	stopSlow := make(chan struct{})
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slowInFlight.Add(1) == slowCount {
			slowStartOnce.Do(func() { close(allSlowStarted) })
		}
		select {
		case <-r.Context().Done():
		case <-stopSlow:
		}
	}))
	defer slowServer.Close()
	defer close(stopSlow)

	slowDest, healthyDest := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'slow',$2,$5,$1,$6),($3,'healthy',$4,$5,$3,$6)`,
		slowDest, slowServer.URL, healthyDest, healthyServer.URL, f.projectID, f.ownerID)

	slowRule, healthyRule := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by)
 VALUES($1,'slow rule',$3,'budget.exhausted',$2,$1,$5),($4,'healthy rule',$3,'budget.exhausted',$6,$4,$5)`,
		slowRule, slowDest, f.projectID, healthyRule, f.ownerID, healthyDest)

	// Queue the 8 slow deliveries FIRST (oldest created_at) so sequential execution
	// would hit all 8 timeouts before starting any healthy alert.
	base := time.Now().UTC().Add(-time.Hour)
	for i := range slowCount {
		mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status,created_at)
 VALUES($1,$2,'budget.exhausted',$3,false,$4,'pending',$5)`,
			uuid.NewString(), slowRule, fmt.Sprintf("slow-%d", i),
			fmt.Sprintf(`{"incident_key":"slow-%d"}`, i), base.Add(time.Duration(i)*time.Millisecond))
	}
	for i := range healthyCount {
		mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status,created_at)
 VALUES($1,$2,'budget.exhausted',$3,false,$4,'pending',$5)`,
			uuid.NewString(), healthyRule, fmt.Sprintf("healthy-%d", i),
			fmt.Sprintf(`{"incident_key":"healthy-%d"}`, i), base.Add(time.Duration(slowCount+i)*time.Millisecond))
	}

	// Use a dedicated pool for the delivery worker so Stat().AcquiredConns() reflects
	// only the worker's own pool usage during outbound HTTP waits.
	workerPool, err := pgxpool.NewWithConfig(t.Context(), pool.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer workerPool.Close()

	policy := egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	sender := notifications.NewSenderWithWebhookTimeout(policy, slowTimeout)

	var acquiredWhileBlocked atomic.Int32
	acquiredWhileBlocked.Store(-1)
	go func() {
		select {
		case <-allHealthyDone:
		case <-time.After(10 * time.Second):
			return
		}
		select {
		case <-allSlowStarted:
		case <-time.After(10 * time.Second):
			return
		}
		// Give recording of the last healthy delivery a moment to finish so only
		// the 8 slow HTTP calls remain in flight.
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if n := workerPool.Stat().AcquiredConns(); n == 0 {
				acquiredWhileBlocked.Store(0)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		acquiredWhileBlocked.Store(workerPool.Stat().AcquiredConns())
	}()

	start := time.Now()
	var healthyElapsed atomic.Int64
	go func() {
		<-allHealthyDone
		healthyElapsed.Store(int64(time.Since(start)))
	}()

	totalElapsed := runSingleNotificationPass(t, pool, notifications.DeliveryConfig{
		Pool:   workerPool,
		NewID:  uuid.NewString,
		Now:    time.Now,
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sender: sender,
	})

	// Sequential execution of 8 x 1.2s timeouts would take >= 9.6s.
	// Concurrent execution with default 16 workers finishes in ~1.2s-2.5s.
	sequentialFloor := time.Duration(slowCount) * slowTimeout / 2
	if totalElapsed >= sequentialFloor {
		t.Fatalf("pass took %v (sequential floor %v); delivery appears sequential", totalElapsed, sequentialFloor)
	}
	if healthyDone.Load() != healthyCount {
		t.Fatalf("delivered %d healthy alerts, want %d", healthyDone.Load(), healthyCount)
	}
	if elapsed := time.Duration(healthyElapsed.Load()); elapsed >= slowTimeout {
		t.Errorf("healthy deliveries took %v >= slow timeout %v; blocked by slow endpoints", elapsed, slowTimeout)
	}
	if got := acquiredWhileBlocked.Load(); got != 0 {
		t.Errorf("worker pgxpool AcquiredConns while blocked in outbound HTTP = %d, want 0", got)
	}

	var deliveredHealthy, failedSlow, remainingLeases int
	if err := pool.QueryRow(t.Context(), `SELECT
 count(*) FILTER (WHERE rule_id=$1 AND status='delivered' AND lease_until IS NULL),
 count(*) FILTER (WHERE rule_id=$2 AND status='failed' AND last_error_code='timeout' AND lease_until IS NULL),
 (SELECT count(*) FROM olp.notification_incident_leases)
 FROM olp.notification_deliveries WHERE rule_id IN ($1,$2)`, healthyRule, slowRule).Scan(&deliveredHealthy, &failedSlow, &remainingLeases); err != nil {
		t.Fatal(err)
	}
	if deliveredHealthy != healthyCount || failedSlow != slowCount || remainingLeases != 0 {
		t.Fatalf("deliveredHealthy=%d failedSlow=%d remainingLeases=%d, want %d/%d/0",
			deliveredHealthy, failedSlow, remainingLeases, healthyCount, slowCount)
	}
}

type sqlCountingTracer struct {
	mu      sync.Mutex
	queries []string
}

func (tr *sqlCountingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	tr.queries = append(tr.queries, data.SQL)
	tr.mu.Unlock()
	return ctx
}

func (tr *sqlCountingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *sqlCountingTracer) countContaining(sub string) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	n := 0
	for _, q := range tr.queries {
		if strings.Contains(q, sub) {
			n++
		}
	}
	return n
}

func TestNotificationWorkerPrefetchesDestinationsAndSecretsOnce(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	keys, installation := notificationKeys(t, pool)

	var signedCount atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OLP-Signature") != "" {
			signedCount.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	// Seed 2 destinations with encrypted secrets and 4 rules sharing them.
	mustExec(t, pool, `UPDATE olp.installation SET active_key_version=$1 WHERE singleton`, keys.Active)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	secret1, secret2 := uuid.NewString(), uuid.NewString()
	if err := keys.Store(t.Context(), tx, installation, secret1, secrets.NotificationSecret, []byte("secret-one"), nil); err != nil {
		t.Fatal(err)
	}
	if err := keys.Store(t.Context(), tx, installation, secret2, secrets.NotificationSecret, []byte("secret-two"), nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	dest1, dest2 := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,secret_id,project_id,etag,created_by)
 VALUES($1,'d1',$3,$5,$7,$1,$8),($2,'d2',$4,$6,$7,$2,$8)`,
		dest1, dest2, receiver.URL, receiver.URL, secret1, secret2, f.projectID, f.ownerID)

	rules := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for i, ruleID := range rules {
		dest := dest1
		if i%2 == 1 {
			dest = dest2
		}
		mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by)
 VALUES($1,$2,$3,'budget.exhausted',$4,$1,$5)`, ruleID, fmt.Sprintf("r-%d", i), f.projectID, dest, f.ownerID)
	}

	const totalDeliveries = 16
	for i := range totalDeliveries {
		mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 VALUES($1,$2,'budget.exhausted',$3,false,'{}','pending')`,
			uuid.NewString(), rules[i%len(rules)], fmt.Sprintf("prefetch-%d", i))
	}

	tracer := &sqlCountingTracer{}
	cfg := pool.Config().Copy()
	cfg.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tracedPool.Close()

	policy := egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	runSingleNotificationPass(t, pool, notifications.DeliveryConfig{
		Pool:         tracedPool,
		Keys:         keys,
		Installation: installation,
		NewID:        uuid.NewString,
		Now:          time.Now,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sender:       notifications.NewSender(policy),
	})

	if signedCount.Load() != totalDeliveries {
		t.Fatalf("signed deliveries = %d, want %d", signedCount.Load(), totalDeliveries)
	}
	if got := tracer.countContaining("FROM olp.notification_rules r\n JOIN olp.notification_destinations d"); got != 1 {
		t.Errorf("batch destination query count = %d, want 1", got)
	}
	if got := tracer.countContaining("FROM olp.secrets WHERE id=ANY"); got != 1 {
		t.Errorf("KeyRing.ReadBatch query count = %d, want 1", got)
	}
	if got := tracer.countContaining("pg_try_advisory_lock"); got != 0 {
		t.Errorf("session advisory lock count = %d, want 0", got)
	}
	if got := tracer.countContaining("pg_advisory_unlock"); got != 0 {
		t.Errorf("session advisory unlock count = %d, want 0", got)
	}
}

func TestNotificationWorkerRechecksPrefetchedDestination(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	dest, rule := uuid.NewString(), uuid.NewString()

	var oldCalls, newCalls atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		newCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer next.Close()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oldCalls.Add(1) == 1 {
			// Change the destination between two claims in the same pass.
			if _, err := pool.Exec(r.Context(), "UPDATE olp.notification_destinations SET url=$2,etag=$3 WHERE id=$1", dest, next.URL, uuid.NewString()); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer old.Close()

	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'target',$2,$3,$1,$4)`, dest, old.URL, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by)
 VALUES($1,'alert',$2,'budget.exhausted',$3,$1,$4)`, rule, f.projectID, dest, f.ownerID)
	for range 2 {
		mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 VALUES($1,$2,'budget.exhausted',$3,false,'{}','pending')`, uuid.NewString(), rule, uuid.NewString())
	}
	cfg := notifications.DeliveryConfig{
		Pool: pool, Concurrency: 1, NewID: uuid.NewString, Now: time.Now,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sender: notifications.NewSender(egress.Policy{
			AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
			PlainHTTPHosts:  []string{"127.0.0.1"},
		}),
	}
	runSingleNotificationPass(t, pool, cfg)
	runSingleNotificationPass(t, pool, cfg)
	if oldCalls.Load() != 1 || newCalls.Load() != 1 {
		t.Fatalf("old/new destination calls = %d/%d, want 1/1", oldCalls.Load(), newCalls.Load())
	}
}

func TestNotificationIncidentKeyOrderingAndLeaseLocking(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	const incidentKey = "shared-incident-key"

	var inFlight, maxInFlight atomic.Int64
	var mu sync.Mutex
	var order []string
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once

	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		var body struct {
			DeliveryID string `json:"delivery_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		order = append(order, body.DeliveryID)
		isFirst := len(order) == 1
		mu.Unlock()

		if isFirst {
			firstOnce.Do(func() { close(firstStarted) })
			<-releaseFirst
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	// Create 2 distinct destinations and rules so pendingChannelDeliverySQL returns
	// both deliveries for the same incidentKey in the same pass.
	dest1, dest2 := uuid.NewString(), uuid.NewString()
	rule1, rule2 := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'d1',$3,$5,$1,$6),($2,'d2',$4,$5,$2,$6)`,
		dest1, dest2, receiver.URL, receiver.URL, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by)
 VALUES($1,'r1',$3,'budget.exhausted',$2,$1,$5),($4,'r2',$3,'budget.exhausted',$6,$4,$5)`,
		rule1, dest1, f.projectID, rule2, f.ownerID, dest2)

	firstID, secondID := uuid.NewString(), uuid.NewString()
	base := time.Now().UTC().Add(-time.Minute)
	mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status,created_at)
 VALUES($1,$2,'budget.exhausted',$5,false,$6,'pending',$7),($3,$4,'budget.exhausted',$5,false,$6,'pending',$8)`,
		firstID, rule1, secondID, rule2, incidentKey,
		fmt.Sprintf(`{"incident_key":%q}`, incidentKey), base, base.Add(time.Second))

	policy := egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	cfg := notifications.DeliveryConfig{
		Pool:        pool,
		NewID:       uuid.NewString,
		Now:         time.Now,
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sender:      notifications.NewSender(policy),
		Concurrency: 8,
	}

	// Start replica 1.
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		notifications.RunDelivery(ctx1, cfg)
	}()
	defer func() { cancel1(); <-done1 }()

	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first delivery did not start")
	}

	// Verify active delivery lease and active incident lease in PostgreSQL while in-flight.
	var hasDeliveryLease, hasIncidentLease bool
	if err := pool.QueryRow(t.Context(), `SELECT
 (SELECT lease_until > now() FROM olp.notification_deliveries WHERE id=$1),
 EXISTS(SELECT 1 FROM olp.notification_incident_leases WHERE incident_key=$2 AND delivery_id=$1 AND leased_until > now())`,
		firstID, incidentKey).Scan(&hasDeliveryLease, &hasIncidentLease); err != nil {
		t.Fatal(err)
	}
	if !hasDeliveryLease || !hasIncidentLease {
		t.Fatalf("while in-flight: hasDeliveryLease=%t hasIncidentLease=%t, want true/true", hasDeliveryLease, hasIncidentLease)
	}

	// Start replica 2 concurrently while replica 1 holds the lease on incidentKey.
	// Replica 2 must not claim or send secondID concurrently.
	runSingleNotificationPass(t, pool, cfg)
	if maxInFlight.Load() != 1 {
		t.Fatalf("concurrent sends for same incidentKey while replica 1 held lease: maxInFlight=%d", maxInFlight.Load())
	}

	// Release the first delivery and wait for both deliveries to complete.
	close(releaseFirst)
	harness.Eventually(t, "both incident deliveries complete", 5*time.Second, func() (bool, string) {
		var delivered int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.notification_deliveries WHERE id IN ($1,$2) AND status='delivered'`, firstID, secondID).Scan(&delivered); err != nil {
			t.Fatal(err)
		}
		return delivered == 2, fmt.Sprintf("delivered=%d", delivered)
	})
	cancel1()
	<-done1

	mu.Lock()
	gotOrder := slices.Clone(order)
	mu.Unlock()
	if !slices.Equal(gotOrder, []string{firstID, secondID}) {
		t.Fatalf("delivery order = %v, want [%s %s]", gotOrder, firstID, secondID)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("max concurrent sends for incidentKey = %d, want 1", maxInFlight.Load())
	}

	// Verify leases were cleared on completion.
	var activeLeases int
	if err := pool.QueryRow(t.Context(), `SELECT
 (SELECT count(*) FROM olp.notification_deliveries WHERE id IN ($1,$2) AND lease_until IS NOT NULL) +
 (SELECT count(*) FROM olp.notification_incident_leases WHERE incident_key=$3)`,
		firstID, secondID, incidentKey).Scan(&activeLeases); err != nil {
		t.Fatal(err)
	}
	if activeLeases != 0 {
		t.Fatalf("expected 0 remaining leases after completion, got %d", activeLeases)
	}

	// Verify an expired incident lease can be cleanly taken over.
	thirdID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status)
 VALUES($1,$2,'budget.exhausted',$3,true,$4,'pending')`,
		thirdID, rule1, incidentKey, fmt.Sprintf(`{"incident_key":%q}`, incidentKey))
	mustExec(t, pool, `INSERT INTO olp.notification_incident_leases(incident_key,delivery_id,leased_until)
 VALUES($1,$2,now()-interval '1 second')`, incidentKey, firstID)
	runSingleNotificationPass(t, pool, cfg)

	var thirdStatus string
	var remainingIncidentLeases int
	if err := pool.QueryRow(t.Context(), `SELECT
 (SELECT status FROM olp.notification_deliveries WHERE id=$1),
 (SELECT count(*) FROM olp.notification_incident_leases WHERE incident_key=$2)`,
		thirdID, incidentKey).Scan(&thirdStatus, &remainingIncidentLeases); err != nil {
		t.Fatal(err)
	}
	if thirdStatus != "delivered" || remainingIncidentLeases != 0 {
		t.Fatalf("after expired lease takeover: status=%s remainingLeases=%d, want delivered/0", thirdStatus, remainingIncidentLeases)
	}
}

func TestNotificationWorkerCancellationRecordsUnknownOutcomeAndClearsLeases(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	const incidentKey = "cancel-incident-key"
	started := make(chan struct{})
	var startOnce sync.Once
	stopReceiver := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-stopReceiver:
		}
	}))
	defer receiver.Close()
	defer close(stopReceiver)

	dest1, dest2 := uuid.NewString(), uuid.NewString()
	rule1, rule2 := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by)
 VALUES($1,'d1',$3,$5,$1,$6),($2,'d2',$4,$5,$2,$6)`,
		dest1, dest2, receiver.URL, receiver.URL, f.projectID, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.notification_rules(id,name,project_id,event,destination_id,etag,created_by)
 VALUES($1,'r1',$3,'budget.exhausted',$2,$1,$5),($4,'r2',$3,'budget.exhausted',$6,$4,$5)`,
		rule1, dest1, f.projectID, rule2, f.ownerID, dest2)

	firstID, secondID := uuid.NewString(), uuid.NewString()
	base := time.Now().UTC().Add(-time.Minute)
	mustExec(t, pool, `INSERT INTO olp.notification_deliveries(id,rule_id,event,dedup_key,resolved,payload,status,created_at)
 VALUES($1,$2,'budget.exhausted',$5,false,$6,'pending',$7),($3,$4,'budget.exhausted',$5,false,$6,'pending',$8)`,
		firstID, rule1, secondID, rule2, incidentKey,
		fmt.Sprintf(`{"incident_key":%q}`, incidentKey), base, base.Add(time.Second))

	policy := egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		notifications.RunDelivery(ctx, notifications.DeliveryConfig{
			Pool:   pool,
			NewID:  uuid.NewString,
			Now:    time.Now,
			Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Sender: notifications.NewSender(policy),
		})
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("outbound call did not start")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit after context cancellation")
	}

	var firstStatus, firstErr string
	var firstAttempts, secondAttempts int
	var secondStatus string
	var remainingLeases int
	if err := pool.QueryRow(t.Context(), `SELECT
 d1.status, COALESCE(d1.last_error_code,''), d1.attempts,
 d2.status, d2.attempts,
 (SELECT count(*) FROM olp.notification_deliveries WHERE id IN ($1,$2) AND lease_until IS NOT NULL) +
 (SELECT count(*) FROM olp.notification_incident_leases WHERE incident_key=$3)
 FROM olp.notification_deliveries d1, olp.notification_deliveries d2
 WHERE d1.id=$1 AND d2.id=$2`, firstID, secondID, incidentKey).Scan(
		&firstStatus, &firstErr, &firstAttempts, &secondStatus, &secondAttempts, &remainingLeases); err != nil {
		t.Fatal(err)
	}
	if firstStatus != "failed" || firstErr != "outcome_unknown" || firstAttempts != 1 {
		t.Errorf("first delivery status=%s err=%s attempts=%d, want failed/outcome_unknown/1", firstStatus, firstErr, firstAttempts)
	}
	if secondStatus != "pending" || secondAttempts != 0 {
		t.Errorf("second delivery status=%s attempts=%d, want pending/0 (must not start after cancellation)", secondStatus, secondAttempts)
	}
	if remainingLeases != 0 {
		t.Errorf("remaining leases after cancellation = %d, want 0", remainingLeases)
	}
}
