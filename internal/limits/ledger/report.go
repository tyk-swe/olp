package ledger

import (
	"fmt"

	"github.com/tyk-swe/olp/internal/domain/attribution"
)

type budgetOwnership struct{ raw, hourly, tool string }

func liveBudgetAggregationSQL(owner budgetOwnership, wherePrefix, resetAtExpr string, pruneHourlyBucket bool) string {
	resetBound := fmt.Sprintf("COALESCE(%s,'-infinity'::timestamptz)", resetAtExpr)
	dailyStart := fmt.Sprintf("GREATEST(w.daily_start,%s)", resetBound)
	weeklyStart := fmt.Sprintf("GREATEST(w.weekly_start,%s)", resetBound)
	monthlyStart := fmt.Sprintf("GREATEST(w.monthly_start,%s)", resetBound)
	minStart := fmt.Sprintf("GREATEST(LEAST(w.daily_start,w.weekly_start,w.monthly_start),%s)", resetBound)
	hourlyBucketFilter := ""
	if pruneHourlyBucket {
		hourlyBucketFilter = fmt.Sprintf("\n AND h.bucket>=date_trunc('hour',%s,'UTC')", minStart)
	}
	return fmt.Sprintf(`SELECT
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=%[6]s AND u.observed_at<w.daily_end),0) AS daily_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=%[7]s AND u.observed_at<w.weekly_end),0) AS weekly_accrued,
 COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at>=%[8]s AND u.observed_at<w.monthly_end),0) AS monthly_accrued,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=%[6]s AND u.observed_at<w.daily_end),0) AS daily_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=%[7]s AND u.observed_at<w.weekly_end),0) AS weekly_charged,
 COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at>=%[8]s AND u.observed_at<w.monthly_end),0) AS monthly_charged,
 COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at>=%[8]s AND u.observed_at<w.monthly_end),0)::bigint AS unpriced_attempts,
 COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at>=%[8]s AND u.observed_at<w.monthly_end),0)::bigint AS uncharged_attempts
 FROM (SELECT f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
 CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
 CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f WHERE %[1]sNOT f.budget_exempt AND (%[2]s)
 AND f.observed_at>=%[9]s AND f.observed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h WHERE %[1]sNOT h.budget_exempt AND (%[3]s)%[5]s
 AND h.budget_bucket>=%[9]s AND h.budget_bucket<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)
 UNION ALL SELECT d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d WHERE %[1]sd.kind IN ('tool','agent') AND d.state='settled' AND (%[4]s)
 AND d.closed_at>=%[9]s AND d.closed_at<GREATEST(w.daily_end,w.weekly_end,w.monthly_end)) u`,
		wherePrefix, owner.raw, owner.hourly, owner.tool, hourlyBucketFilter, dailyStart, weeklyStart, monthlyStart, minStart)
}

func budgetTotalsSQL(owner budgetOwnership, basis, accountWhere string) string {
	return fmt.Sprintf(` FROM olp.budget_windows(now()) w
 LEFT JOIN LATERAL (SELECT a.spend_reset_at FROM olp.aggregate_budget_accounts a WHERE %s) rst ON true,
 LATERAL (%s) t
 , LATERAL (SELECT %s='charge' AS charged) basis`, accountWhere, liveBudgetAggregationSQL(owner, "", "rst.spend_reset_at", true), basis)
}

func budgetReportProjectionSQL(fromSQL string) string {
	return `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts)` + fromSQL + `)`
}

func materializedBudgetTotalsSQL(s storage, ownerID string, owner budgetOwnership, basis, resetAtExpr string) string {
	return fmt.Sprintf(` FROM olp.budget_windows(now()) w,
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
  FROM %s cw WHERE cw.%s=%s
  AND ((cw.window_kind='day' AND cw.window_id=w.daily_id)
    OR (cw.window_kind='week' AND cw.window_id=w.weekly_id)
    OR (cw.window_kind='month' AND cw.window_id=w.monthly_id))) mat
 LEFT JOIN LATERAL (%s) live ON NOT mat.ready
 , LATERAL (SELECT
  CASE WHEN mat.ready THEN mat.daily_accrued ELSE live.daily_accrued END AS daily_accrued,
  CASE WHEN mat.ready THEN mat.weekly_accrued ELSE live.weekly_accrued END AS weekly_accrued,
  CASE WHEN mat.ready THEN mat.monthly_accrued ELSE live.monthly_accrued END AS monthly_accrued,
  CASE WHEN mat.ready THEN mat.daily_charged ELSE live.daily_charged END AS daily_charged,
  CASE WHEN mat.ready THEN mat.weekly_charged ELSE live.weekly_charged END AS weekly_charged,
  CASE WHEN mat.ready THEN mat.monthly_charged ELSE live.monthly_charged END AS monthly_charged,
  CASE WHEN mat.ready THEN mat.unpriced_attempts ELSE live.unpriced_attempts END AS unpriced_attempts,
  CASE WHEN mat.ready THEN mat.uncharged_attempts ELSE live.uncharged_attempts END AS uncharged_attempts) t
 , LATERAL (SELECT %s='charge' AS charged) basis`, s.table, s.column, ownerID, liveBudgetAggregationSQL(owner, "NOT mat.ready AND ", resetAtExpr, false), basis)
}

func KeyBudgetSQL(key string) string {
	return budgetReportProjectionSQL(materializedBudgetTotalsSQL(keyWindows, key+".id", budgetOwnership{
		"(f.api_key_id=" + key + ".id OR f.agent_principal_id=" + key + ".id)",
		"(h.api_key_id=" + key + ".id OR h.agent_principal_id=" + key + ".id)",
		"EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='key' AND o.owner_id=" + key + ".id)",
	}, "COALESCE("+key+".effective_limits->>'cost_basis','cost')", key+".spend_reset_at"))
}

// KeyTotalBudgetSQL returns a jsonb object describing the key's lifetime or
// custom-duration total spend window when total_cost_limit is configured, or
// NULL when the key has no total_cost_limit.
func KeyTotalBudgetSQL(key string) string {
	return `(SELECT CASE WHEN ` + key + `.effective_limits->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object(
 'accrued',CASE WHEN COALESCE(` + key + `.effective_limits->>'cost_basis','cost')='charge' THEN COALESCE(cw.charged,0) ELSE COALESCE(cw.accrued,0) END::text,
 'effective_limit',((` + key + `.effective_limits->>'total_cost_limit')::numeric+COALESCE(rw.rollover_credit,0))::text,
 'rollover_adjustment',COALESCE(rw.rollover_credit-rw.rollover_debt,0)::text,
 'window_ends_at',tw.end_at,
 'budget_duration',` + key + `.effective_limits->>'budget_duration') END
 FROM olp.custom_budget_window(COALESCE(` + key + `.spend_reset_at,` + key + `.created_at),olp.parse_budget_duration_secs(` + key + `.effective_limits->>'budget_duration'),now()) tw
 LEFT JOIN olp.api_key_cost_windows cw ON cw.api_key_id=` + key + `.id AND cw.window_kind='total' AND cw.window_id=tw.window_id
 LEFT JOIN olp.budget_window_rollovers rw ON rw.owner_id=` + key + `.id AND rw.window_kind='total' AND rw.window_id=tw.window_id)`
}

type totalBudgetSpec struct {
	policyExpr   string
	accountWhere string
}

func totalWindowJoinSQL(owner budgetOwnership, spec totalBudgetSpec) string {
	return fmt.Sprintf(`
 LEFT JOIN LATERAL (
  SELECT tw.window_id,tw.start_at,tw.end_at
  FROM (SELECT 1) _
  LEFT JOIN olp.aggregate_budget_accounts a ON %[2]s
  CROSS JOIN LATERAL olp.custom_budget_window(
   COALESCE(GREATEST(a.spend_reset_at,a.total_anchor_at),a.created_at,now()),
   olp.parse_budget_duration_secs(%[1]s->>'budget_duration'),now()
  ) tw
 ) tw ON (%[1]s->>'total_cost_limit' IS NOT NULL)
 LEFT JOIN LATERAL (SELECT
  COALESCE(SUM(u.cost),0) AS total_accrued,
  COALESCE(SUM(u.charge),0) AS total_charged
  FROM (SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
  FROM olp.attempt_usage_facts f WHERE NOT f.budget_exempt AND (%[3]s)
  AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
  UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
  FROM olp.attempt_usage_hourly h WHERE NOT h.budget_exempt AND (%[4]s)
  AND h.bucket>=date_trunc('hour',tw.start_at,'UTC')
  AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
  UNION ALL SELECT d.observed_cost,d.observed_charge
  FROM olp.execution_debits d WHERE d.kind IN ('tool','agent') AND d.state='settled' AND (%[5]s)
  AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at) u) tt ON (%[1]s->>'total_cost_limit' IS NOT NULL)`,
		spec.policyExpr, spec.accountWhere, owner.raw, owner.hourly, owner.tool)
}

func budgetReportWithTotalSQL(owner budgetOwnership, basis string, spec totalBudgetSpec) string {
	return `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'window_ends_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'window_ends_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'window_ends_at',w.monthly_end),
 'total',CASE WHEN ` + spec.policyExpr + `->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(` + spec.policyExpr + `->>'total_cost_limit')::numeric::text,'window_ends_at',tw.end_at,'budget_duration',` + spec.policyExpr + `->>'budget_duration') END,
 'cost_basis',CASE WHEN basis.charged THEN 'charge' ELSE 'cost' END,
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts)` +
		budgetTotalsSQL(owner, basis, spec.accountWhere) + totalWindowJoinSQL(owner, spec) + `)`
}

func GroupBudgetSQL(group string) string {
	owner := budgetOwnership{
		"f.budget_group_id=" + group + ".id",
		"h.budget_group_id=" + group + ".id",
		"EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=" + group + ".id)",
	}
	totalJoin := fmt.Sprintf(`
 LEFT JOIN LATERAL olp.custom_budget_window(COALESCE(GREATEST(%[1]s.spend_reset_at,%[1]s.total_anchor_at),%[1]s.created_at),olp.parse_budget_duration_secs(%[1]s.effective_limits->>'budget_duration'),now()) tw ON %[1]s.effective_limits->>'total_cost_limit' IS NOT NULL
 LEFT JOIN LATERAL (SELECT
  CASE WHEN mat_t.ready THEN mat_t.accrued ELSE live_t.accrued END AS total_accrued,
  CASE WHEN mat_t.ready THEN mat_t.charged ELSE live_t.charged END AS total_charged
  FROM (SELECT count(*)=1 AS ready,COALESCE(MAX(cw.accrued),0) AS accrued,COALESCE(MAX(cw.charged),0) AS charged
   FROM olp.budget_group_cost_windows cw WHERE cw.budget_group_id=%[1]s.id AND cw.window_kind='total' AND cw.window_id=tw.window_id) mat_t
  LEFT JOIN LATERAL (SELECT COALESCE(SUM(u.cost),0) AS accrued,COALESCE(SUM(u.charge),0) AS charged FROM (
   SELECT (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,(COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge
   FROM olp.attempt_usage_facts f WHERE NOT mat_t.ready AND NOT f.budget_exempt AND (%[2]s) AND f.observed_at>=tw.start_at AND f.observed_at<tw.end_at
   UNION ALL SELECT (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric
   FROM olp.attempt_usage_hourly h WHERE NOT mat_t.ready AND NOT h.budget_exempt AND (%[3]s) AND h.budget_bucket>=tw.start_at AND h.budget_bucket<tw.end_at
   UNION ALL SELECT d.observed_cost,d.observed_charge
   FROM olp.execution_debits d WHERE NOT mat_t.ready AND d.kind IN ('tool','agent') AND d.state='settled' AND (%[4]s) AND d.closed_at>=tw.start_at AND d.closed_at<tw.end_at
  ) u) live_t ON NOT mat_t.ready) tt ON %[1]s.effective_limits->>'total_cost_limit' IS NOT NULL`,
		group, owner.raw, owner.hourly, owner.tool)
	return `(SELECT jsonb_build_object(
 'daily',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END::text,'limit',(` + group + `.effective_limits->>'daily_cost_limit')::numeric::text,
 'remaining',CASE WHEN ` + group + `.effective_limits->>'daily_cost_limit' IS NULL THEN NULL ELSE GREATEST((` + group + `.effective_limits->>'daily_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.daily_charged ELSE t.daily_accrued END),0)::text END,'reset_at',w.daily_end),
 'weekly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END::text,'limit',(` + group + `.effective_limits->>'weekly_cost_limit')::numeric::text,
 'remaining',CASE WHEN ` + group + `.effective_limits->>'weekly_cost_limit' IS NULL THEN NULL ELSE GREATEST((` + group + `.effective_limits->>'weekly_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.weekly_charged ELSE t.weekly_accrued END),0)::text END,'reset_at',w.weekly_end),
 'monthly',jsonb_build_object('accrued',CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END::text,'limit',(` + group + `.effective_limits->>'monthly_cost_limit')::numeric::text,
 'remaining',CASE WHEN ` + group + `.effective_limits->>'monthly_cost_limit' IS NULL THEN NULL ELSE GREATEST((` + group + `.effective_limits->>'monthly_cost_limit')::numeric-(CASE WHEN basis.charged THEN t.monthly_charged ELSE t.monthly_accrued END),0)::text END,'reset_at',w.monthly_end),
 'total',CASE WHEN ` + group + `.effective_limits->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_build_object('accrued',CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END::text,'limit',(` + group + `.effective_limits->>'total_cost_limit')::numeric::text,
 'remaining',GREATEST((` + group + `.effective_limits->>'total_cost_limit')::numeric-(CASE WHEN basis.charged THEN tt.total_charged ELSE tt.total_accrued END),0)::text,'reset_at',tw.end_at,'window_ends_at',tw.end_at,'budget_duration',` + group + `.effective_limits->>'budget_duration') END,
 'cost_basis',COALESCE(` + group + `.effective_limits->>'cost_basis','cost'),
 'unpriced_attempts',t.unpriced_attempts,'uncharged_attempts',t.uncharged_attempts)` +
		materializedBudgetTotalsSQL(groupWindows, group+".id", owner, "COALESCE("+group+".effective_limits->>'cost_basis','cost')", group+".spend_reset_at") + totalJoin + `)`
}

func budgetProjectSQL(key, provider, route string) string {
	return fmt.Sprintf("COALESCE((SELECT project_id FROM olp.api_keys WHERE id=%s),(SELECT project_id FROM olp.providers WHERE id=%s),(SELECT project_id FROM olp.routes WHERE slug=%s))", key, provider, route)
}
func usageProjectSQL(alias string) string {
	return budgetProjectSQL(alias+".api_key_id", alias+".provider_id", alias+".route_slug")
}

func usageInProjectsSQL(alias, projects string) string {
	return fmt.Sprintf(`(%[1]s.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IN (%[2]s)))
 OR ((%[1]s.api_key_id IS NULL OR %[1]s.api_key_id = ANY(ARRAY(SELECT id FROM olp.api_keys WHERE project_id IS NULL)))
 AND COALESCE((SELECT project_id FROM olp.providers WHERE id=%[1]s.provider_id),
              (SELECT project_id FROM olp.routes WHERE slug=%[1]s.route_slug)) IN (%[2]s)))`, alias, projects)
}

func aggregateFactLabelsSQL(alias string) string {
	return fmt.Sprintf(`((COALESCE(%[1]s.attribution,'{}'::jsonb) - '%[2]s') || CASE WHEN NULLIF(%[1]s.delegation_pair_digest,'') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('%[2]s',%[1]s.delegation_pair_digest) END)`, alias, attribution.DelegationPairKey)
}

func InstallationBudgetSQL(installation string) string {
	return budgetReportWithTotalSQL(
		budgetOwnership{"true", "true", "true"},
		"COALESCE("+installation+".budget_policy->>'cost_basis','cost')",
		totalBudgetSpec{policyExpr: installation + ".budget_policy", accountWhere: "a.installation_id=" + installation + ".id"},
	)
}

func ProjectBudgetSQL(project string) string {
	return budgetReportWithTotalSQL(
		budgetOwnership{usageInProjectsSQL("f", project+".id"), usageInProjectsSQL("h", project+".id"), "d.project_id=" + project + ".id"},
		"COALESCE("+project+".budget_policy->>'cost_basis','cost')",
		totalBudgetSpec{policyExpr: project + ".budget_policy", accountWhere: "a.project_id=" + project + ".id AND a.attribution_key IS NULL"},
	)
}

func AttributionBudgetsSQL(project string) string {
	return `(SELECT COALESCE(jsonb_object_agg(label,pair_usage),'{}'::jsonb) FROM (
 SELECT b.key AS label,jsonb_object_agg(v.key,` + budgetReportWithTotalSQL(budgetOwnership{
		usageInProjectsSQL("f", project+".id") + " AND " + aggregateFactLabelsSQL("f") + "->>b.key=v.key",
		usageInProjectsSQL("h", project+".id") + " AND " + aggregateFactLabelsSQL("h") + "->>b.key=v.key",
		"EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=" + project + ".id AND a.attribution_key=b.key AND a.attribution_value=v.key)",
	}, "COALESCE(v.value->>'cost_basis','cost')", totalBudgetSpec{
		policyExpr:   "v.value",
		accountWhere: "a.project_id=" + project + ".id AND a.attribution_key=b.key AND a.attribution_value=v.key",
	}) + `) AS pair_usage
 FROM jsonb_each(` + project + `.attribution_budgets) b CROSS JOIN LATERAL jsonb_each(b.value) v GROUP BY b.key
) grouped)`
}

func DelegationPairBudgetSQL(project, pair string) string {
	return budgetReportWithTotalSQL(budgetOwnership{
		usageProjectSQL("f") + "=" + project + ".id AND f.delegation_pair_digest=" + pair + ".digest",
		usageProjectSQL("h") + "=" + project + ".id AND h.delegation_pair_digest=" + pair + ".digest",
		"EXISTS(SELECT 1 FROM olp.execution_debit_owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.owner_id WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND a.project_id=" + project + ".id AND a.attribution_key='delegation_pair' AND a.attribution_value=" + pair + ".digest)",
	}, "COALESCE("+project+".attribution_budgets->'delegation_pair'->"+pair+".digest->>'cost_basis','cost')", totalBudgetSpec{
		policyExpr:   project + ".attribution_budgets->'delegation_pair'->" + pair + ".digest",
		accountWhere: "a.project_id=" + project + ".id AND a.attribution_key='delegation_pair' AND a.attribution_value=" + pair + ".digest",
	})
}

func OrganizationBudgetSQL(organization string) string {
	projects := "SELECT id FROM olp.projects WHERE organization_id=" + organization + ".id"
	return budgetReportWithTotalSQL(
		budgetOwnership{usageInProjectsSQL("f", projects), usageInProjectsSQL("h", projects), "d.project_id IN (" + projects + ")"},
		"COALESCE("+organization+".budget_policy->>'cost_basis','cost')",
		totalBudgetSpec{policyExpr: organization + ".budget_policy", accountWhere: "a.organization_id=" + organization + ".id"},
	)
}
