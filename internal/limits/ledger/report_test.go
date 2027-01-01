package ledger

import (
	"strings"
	"testing"
)

func TestBudgetSQLQueries(t *testing.T) {
	t.Parallel()

	const hourlyBucketFilter = `AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')`

	tests := []struct {
		name               string
		got                string
		want               string
		wantHourlyBucket   bool
		wantMaterializedFB bool
	}{
		{
			name: "KeyBudgetSQL",
			got:  KeyBudgetSQL("k"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w,
 LATERAL (SELECT
  count(*)=3 AS ready,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='day'),0) AS daily_accrued,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='week'),0) AS weekly_accrued,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='month'),0) AS monthly_accrued,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='day'),0) AS daily_charged,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='week'),0) AS weekly_charged,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='month'),0) AS monthly_charged,
  COALESCE(MAX(cw.unpriced_attempts) FILTER (WHERE cw.window_kind='month'),0)::bigint AS unpriced_attempts,
  COALESCE(MAX(cw.uncharged_attempts) FILTER (WHERE cw.window_kind='month'),0)::bigint AS uncharged_attempts
  FROM olp.api_key_cost_windows cw WHERE cw.api_key_id=k.id
  AND ((cw.window_kind='day' AND cw.window_id=w.daily_id)
    OR (cw.window_kind='week' AND cw.window_id=w.weekly_id)
    OR (cw.window_kind='month' AND cw.window_id=w.monthly_id))) mat
 LEFT JOIN LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT mat.ready AND NOT f.budget_exempt AND ((f.api_key_id=k.id OR f.agent_principal_id=k.id))
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT mat.ready AND NOT h.budget_exempt AND ((h.api_key_id=k.id OR h.agent_principal_id=k.id))
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE NOT mat.ready AND d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='key' AND o.owner_id=k.id))
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(k.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) live ON NOT mat.ready
 , LATERAL (SELECT
  CASE WHEN mat.ready THEN mat.daily_accrued ELSE live.daily_accrued END AS daily_accrued,
  CASE WHEN mat.ready THEN mat.weekly_accrued ELSE live.weekly_accrued END AS weekly_accrued,
  CASE WHEN mat.ready THEN mat.monthly_accrued ELSE live.monthly_accrued END AS monthly_accrued,
  CASE WHEN mat.ready THEN mat.daily_charged ELSE live.daily_charged END AS daily_charged,
  CASE WHEN mat.ready THEN mat.weekly_charged ELSE live.weekly_charged END AS weekly_charged,
  CASE WHEN mat.ready THEN mat.monthly_charged ELSE live.monthly_charged END AS monthly_charged,
  CASE WHEN mat.ready THEN mat.unpriced_attempts ELSE live.unpriced_attempts END AS unpriced_attempts,
  CASE WHEN mat.ready THEN mat.uncharged_attempts ELSE live.uncharged_attempts END AS uncharged_attempts) t
 , LATERAL (SELECT COALESCE(k.effective_limits->>'cost_basis','cost')='charge' AS charged) basis)`,
			wantHourlyBucket:   false,
			wantMaterializedFB: true,
		},
		{
			name: "GroupBudgetSQL",
			got:  GroupBudgetSQL("g"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'limit',(g.effective_limits->>'daily_cost_limit')::numeric::text,
 'remaining',CASE WHEN g.effective_limits->>'daily_cost_limit' IS NULL THEN NULL ELSE GREATEST((g.effective_limits->>'daily_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END),0)::text END,'reset_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'limit',(g.effective_limits->>'weekly_cost_limit')::numeric::text,
 'remaining',CASE WHEN g.effective_limits->>'weekly_cost_limit' IS NULL THEN NULL ELSE GREATEST((g.effective_limits->>'weekly_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END),0)::text END,'reset_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'limit',(g.effective_limits->>'monthly_cost_limit')::numeric::text,
 'remaining',CASE WHEN g.effective_limits->>'monthly_cost_limit' IS NULL THEN NULL ELSE GREATEST((g.effective_limits->>'monthly_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END),0)::text END,'reset_at',w.monthly_end),
 'total',CASE WHEN g.effective_limits->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(g.effective_limits->>'total_cost_limit')::numeric::text,
 'remaining',GREATEST((g.effective_limits->>'total_cost_limit')::numeric-(CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END),0)::text,'reset_at',tw.end_at,'window_ends_at',tw.end_at,'budget_duration',g.effective_limits->>'budget_duration') END,
 'cost_basis',COALESCE(g.effective_limits->>'cost_basis','cost'),
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w,
 LATERAL (SELECT
  count(*)=3 AS ready,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='day'),0) AS daily_accrued,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='week'),0) AS weekly_accrued,
  COALESCE(MAX(cw.accrued) FILTER (WHERE cw.window_kind='month'),0) AS monthly_accrued,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='day'),0) AS daily_charged,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='week'),0) AS weekly_charged,
  COALESCE(MAX(cw.charged) FILTER (WHERE cw.window_kind='month'),0) AS monthly_charged,
  COALESCE(MAX(cw.unpriced_attempts) FILTER (WHERE cw.window_kind='month'),0)::bigint AS unpriced_attempts,
  COALESCE(MAX(cw.uncharged_attempts) FILTER (WHERE cw.window_kind='month'),0)::bigint AS uncharged_attempts
  FROM olp.budget_group_cost_windows cw WHERE cw.budget_group_id=g.id
  AND ((cw.window_kind='day' AND cw.window_id=w.daily_id)
    OR (cw.window_kind='week' AND cw.window_id=w.weekly_id)
    OR (cw.window_kind='month' AND cw.window_id=w.monthly_id))) mat
 LEFT JOIN LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT mat.ready AND NOT f.budget_exempt AND (f.budget_group_id=g.id)
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT mat.ready AND NOT h.budget_exempt AND (h.budget_group_id=g.id)
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE NOT mat.ready AND d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=g.id))
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(g.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) live ON NOT mat.ready
 , LATERAL (SELECT
  CASE WHEN mat.ready THEN mat.daily_accrued ELSE live.daily_accrued END AS daily_accrued,
  CASE WHEN mat.ready THEN mat.weekly_accrued ELSE live.weekly_accrued END AS weekly_accrued,
  CASE WHEN mat.ready THEN mat.monthly_accrued ELSE live.monthly_accrued END AS monthly_accrued,
  CASE WHEN mat.ready THEN mat.daily_charged ELSE live.daily_charged END AS daily_charged,
  CASE WHEN mat.ready THEN mat.weekly_charged ELSE live.weekly_charged END AS weekly_charged,
  CASE WHEN mat.ready THEN mat.monthly_charged ELSE live.monthly_charged END AS monthly_charged,
  CASE WHEN mat.ready THEN mat.unpriced_attempts ELSE live.unpriced_attempts END AS unpriced_attempts,
  CASE WHEN mat.ready THEN mat.uncharged_attempts ELSE live.uncharged_attempts END AS uncharged_attempts) t
 , LATERAL (SELECT COALESCE(g.effective_limits->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL olp.custom_budget_window(COALESCE(GREATEST(g.spend_reset_at,g.total_anchor_at),g.created_at),olp.parse_budget_duration_secs(g.effective_limits->>'budget_duration'),now()) tw ON g.effective_limits->>'total_cost_limit' IS NOT NULL
 LEFT JOIN LATERAL (SELECT
  CASE WHEN mat_t.ready THEN mat_t.accrued ELSE live_t.accrued END AS total_accrued,
  CASE WHEN mat_t.ready THEN mat_t.charged ELSE live_t.charged END AS total_charged
  FROM (SELECT count(*)=1 AS ready,COALESCE(MAX(cw.accrued),0) AS accrued,COALESCE(MAX(cw.charged),0) AS charged
   FROM olp.budget_group_cost_windows cw WHERE cw.budget_group_id=g.id AND cw.window_kind='total' AND cw.window_id=tw.window_id) mat_t
  LEFT JOIN LATERAL (SELECT COALESCE(SUM(u.cost),0) AS accrued,COALESCE(SUM(u.charge),0) AS charged FROM (
   SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
   FROM olp.attempt_usage_facts f WHERE NOT mat_t.ready AND NOT f.budget_exempt AND (f.budget_group_id=g.id) AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
   UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
   FROM olp.attempt_usage_hourly h WHERE NOT mat_t.ready AND NOT h.budget_exempt AND (h.budget_group_id=g.id) AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
   UNION ALL SELECT d.observed_cost,d.observed_charge
   FROM olp.execution_debits d WHERE NOT mat_t.ready AND d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=g.id)) AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at
  ) u) live_t ON NOT mat_t.ready) tt ON g.effective_limits->>'total_cost_limit' IS NOT NULL)`,
			wantHourlyBucket:   false,
			wantMaterializedFB: true,
		},
		{
			name: "InstallationBudgetSQL",
			got:  InstallationBudgetSQL("inst"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN inst.budget_policy->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(inst.budget_policy->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',inst.budget_policy->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE a.installation_id=inst.id) rst ON true,
 LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND (true)
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND (true)
 AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (true)
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) t
 , LATERAL (SELECT COALESCE(inst.budget_policy->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON a.installation_id=inst.id
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(inst.budget_policy->>'budget_duration'),now()
  ) tw
 ) tw ON (inst.budget_policy->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND (true)
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND (true)
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (true)
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (inst.budget_policy->>'total_cost_limit' IS NOT NULL))`,
			wantHourlyBucket:   true,
			wantMaterializedFB: false,
		},
		{
			name: "ProjectBudgetSQL",
			got:  ProjectBudgetSQL("p"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN p.budget_policy->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(p.budget_policy->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',p.budget_policy->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE a.project_id=p.id AND a.attribution_key IS NULL) rst ON true,
 LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (p.id))))
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (p.id))))
 AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (d.project_id=p.id)
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) t
 , LATERAL (SELECT COALESCE(p.budget_policy->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON a.project_id=p.id AND a.attribution_key IS NULL
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(p.budget_policy->>'budget_duration'),now()
  ) tw
 ) tw ON (p.budget_policy->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (p.id))))
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (p.id))))
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (d.project_id=p.id)
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (p.budget_policy->>'total_cost_limit' IS NOT NULL))`,
			wantHourlyBucket:   true,
			wantMaterializedFB: false,
		},
		{
			name: "AttributionBudgetsSQL",
			got:  AttributionBudgetsSQL("p"),
			want: `(SELECT COALESCE(jsonb_object_agg(label,pair_usage),'{}'::jsonb) FROM (
 SELECT b.key AS label,jsonb_object_agg(v.key,(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN v.value->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(v.value->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',v.value->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE a.project_id=p.id AND a.attribution_key=b.key AND a.attribution_value=v.key) rst ON true,
 LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (p.id))) AND ((COALESCE(f.attribution,'{}'::jsonb) - 'delegation_pair') || CASE WHEN NULLIF(f.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('delegation_pair',f.delegation_pair_digest) END)->>b.key=v.key)
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (p.id))) AND ((COALESCE(h.attribution,'{}'::jsonb) - 'delegation_pair') || CASE WHEN NULLIF(h.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('delegation_pair',h.delegation_pair_digest) END)->>b.key=v.key)
 AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=p.id AND a.attribution_key=b.key AND a.attribution_value=v.key))
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) t
 , LATERAL (SELECT COALESCE(v.value->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON a.project_id=p.id AND a.attribution_key=b.key AND a.attribution_value=v.key
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(v.value->>'budget_duration'),now()
  ) tw
 ) tw ON (v.value->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (p.id))) AND ((COALESCE(f.attribution,'{}'::jsonb) - 'delegation_pair') || CASE WHEN NULLIF(f.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('delegation_pair',f.delegation_pair_digest) END)->>b.key=v.key)
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (p.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (p.id))) AND ((COALESCE(h.attribution,'{}'::jsonb) - 'delegation_pair') || CASE WHEN NULLIF(h.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('delegation_pair',h.delegation_pair_digest) END)->>b.key=v.key)
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=p.id AND a.attribution_key=b.key AND a.attribution_value=v.key))
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (v.value->>'total_cost_limit' IS NOT NULL))) AS pair_usage
 FROM jsonb_each(p.attribution_budgets) b CROSS JOIN LATERAL jsonb_each(b.value) v GROUP BY b.key
) grouped)`,
			wantHourlyBucket:   true,
			wantMaterializedFB: false,
		},
		{
			name: "DelegationPairBudgetSQL",
			got:  DelegationPairBudgetSQL("p", "dp"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN p.attribution_budgets->'delegation_pair'->dp.digest->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(p.attribution_budgets->'delegation_pair'->dp.digest->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',p.attribution_budgets->'delegation_pair'->dp.digest->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE a.project_id=p.id AND a.attribution_key='delegation_pair' AND a.attribution_value=dp.digest) rst ON true,
 LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND (COALESCE((SELECT project_id FROM olp.api_keys WHERE id=f.api_key_id),(SELECT project_id FROM olp.providers WHERE id=f.provider_id),(SELECT project_id FROM olp.routes WHERE slug=f.route_slug))=p.id AND f.delegation_pair_digest=dp.digest)
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND (COALESCE((SELECT project_id FROM olp.api_keys WHERE id=h.api_key_id),(SELECT project_id FROM olp.providers WHERE id=h.provider_id),(SELECT project_id FROM olp.routes WHERE slug=h.route_slug))=p.id AND h.delegation_pair_digest=dp.digest)
 AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=p.id AND a.attribution_key='delegation_pair' AND a.attribution_value=dp.digest))
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) t
 , LATERAL (SELECT COALESCE(p.attribution_budgets->'delegation_pair'->dp.digest->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON a.project_id=p.id AND a.attribution_key='delegation_pair' AND a.attribution_value=dp.digest
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(p.attribution_budgets->'delegation_pair'->dp.digest->>'budget_duration'),now()
  ) tw
 ) tw ON (p.attribution_budgets->'delegation_pair'->dp.digest->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND (COALESCE((SELECT project_id FROM olp.api_keys WHERE id=f.api_key_id),(SELECT project_id FROM olp.providers WHERE id=f.provider_id),(SELECT project_id FROM olp.routes WHERE slug=f.route_slug))=p.id AND f.delegation_pair_digest=dp.digest)
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND (COALESCE((SELECT project_id FROM olp.api_keys WHERE id=h.api_key_id),(SELECT project_id FROM olp.providers WHERE id=h.provider_id),(SELECT project_id FROM olp.routes WHERE slug=h.route_slug))=p.id AND h.delegation_pair_digest=dp.digest)
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=p.id AND a.attribution_key='delegation_pair' AND a.attribution_value=dp.digest))
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (p.attribution_budgets->'delegation_pair'->dp.digest->>'total_cost_limit' IS NOT NULL))`,
			wantHourlyBucket:   true,
			wantMaterializedFB: false,
		},
		{
			name: "OrganizationBudgetSQL",
			got:  OrganizationBudgetSQL("org"),
			want: `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN org.budget_policy->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(org.budget_policy->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',org.budget_policy->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts) FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE a.organization_id=org.id) rst ON true,
 LATERAL (SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.daily_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.weekly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=GREATEST(w.monthly_start,COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (SELECT id FROM olp.projects WHERE organization_id=org.id))))
 AND f.observed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (SELECT id FROM olp.projects WHERE organization_id=org.id))))
 AND h.bucket>=date_trunc('hour',GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)),'UTC')
 AND h.budget_bucket>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (d.project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id))
 AND d.closed_at>=GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),COALESCE(rst.spend_reset_at,'-infinity'::timestamptz)) AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u) t
 , LATERAL (SELECT COALESCE(org.budget_policy->>'cost_basis','cost')='charge' AS charged) basis
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON a.organization_id=org.id
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(org.budget_policy->>'budget_duration'),now()
  ) tw
 ) tw ON (org.budget_policy->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND ((f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id)))
 OR ((f.api_key_id IS NULL OR f.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=f.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=f.route_slug)) IN (SELECT id FROM olp.projects WHERE organization_id=org.id))))
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND ((h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id)))
 OR ((h.api_key_id IS NULL OR h.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=h.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=h.route_slug)) IN (SELECT id FROM olp.projects WHERE organization_id=org.id))))
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (d.project_id IN (SELECT id FROM olp.projects WHERE organization_id=org.id))
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (org.budget_policy->>'total_cost_limit' IS NOT NULL))`,
			wantHourlyBucket:   true,
			wantMaterializedFB: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.got != tc.want {
				t.Fatalf("generated SQL mismatch for %s:\ngot:\n%s\n\nwant:\n%s", tc.name, tc.got, tc.want)
			}
			if got := strings.Contains(tc.got, hourlyBucketFilter); got != tc.wantHourlyBucket {
				t.Fatalf("%s: hourly bucket filter presence = %v, want %v", tc.name, got, tc.wantHourlyBucket)
			}
			if got := strings.Contains(tc.got, "WHERE NOT mat.ready AND "); got != tc.wantMaterializedFB {
				t.Fatalf("%s: materialized fallback WHERE prefix presence = %v, want %v", tc.name, got, tc.wantMaterializedFB)
			}
		})
	}
}
