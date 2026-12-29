package ledger

import "fmt"

type storage struct{ table, column string }

var (
	keyWindows       = storage{"olp.api_key_cost_windows", "api_key_id"}
	groupWindows     = storage{"olp.budget_group_cost_windows", "budget_group_id"}
	endUserWindows   = storage{"olp.end_user_cost_windows", "account_id"}
	aggregateWindows = storage{"olp.aggregate_cost_windows", "account_id"}
)

func buildCostDeltaSQL(s storage, totalMetaCTE string) string {
	withTotal := totalMetaCTE != ""
	metaClause := ""
	totalDeltaClause := ""
	insertSelect := `SELECT $1::uuid,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM deltas`
	totalProjection := ""
	if withTotal {
		metaClause = "\n " + totalMetaCTE + ","
		totalDeltaClause = "\n  UNION ALL\n  SELECT 'total'::text,total_id,$2::text::numeric,0::bigint,$4::text::numeric,0::bigint FROM total_meta WHERE has_total"
		insertSelect = `-- Late delivery still returns balances so the request's reservation can be released.
 SELECT $1::uuid,window_kind,window_id,
  CASE WHEN before_reset THEN 0 ELSE accrued END,
  CASE WHEN before_reset THEN 0 ELSE unpriced_attempts END,
  CASE WHEN before_reset THEN 0 ELSE charged END,
  CASE WHEN before_reset THEN 0 ELSE uncharged_attempts END
 FROM deltas CROSS JOIN total_meta`
		totalProjection = `,
 MAX(window_id) FILTER(WHERE window_kind='total')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='total')::text,
 MAX(charged) FILTER(WHERE window_kind='total')::text,
 (SELECT total_start FROM total_meta),(SELECT total_end FROM total_meta),NULL::timestamptz`
	}
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($6::timestamptz)),%s
 deltas (window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts) AS (
  SELECT 'day'::text,(SELECT daily_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint
  UNION ALL
  SELECT 'month'::text,(SELECT monthly_id FROM budget_calendar),$2::text::numeric,$3::bigint,$4::text::numeric,$5::bigint
  UNION ALL
  SELECT 'week'::text,(SELECT weekly_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint%s
 ), applied AS (
 INSERT INTO %[3]s (%[4]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 %[5]s
 ON CONFLICT (%[4]s,window_kind,window_id) DO UPDATE SET
 accrued=%[3]s.accrued+EXCLUDED.accrued,
 unpriced_attempts=%[3]s.unpriced_attempts+EXCLUDED.unpriced_attempts,
 charged=%[3]s.charged+EXCLUDED.charged,
 uncharged_attempts=%[3]s.uncharged_attempts+EXCLUDED.uncharged_attempts
 RETURNING %[4]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
 ) SELECT %[4]s::text,
 MAX(window_id) FILTER(WHERE window_kind='day')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='day')::text,
 MAX(charged) FILTER(WHERE window_kind='day')::text,
 MAX(window_id) FILTER(WHERE window_kind='month')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='month')::text,
 MAX(charged) FILTER(WHERE window_kind='month')::text,
 MAX(unpriced_attempts) FILTER(WHERE window_kind='month')::bigint,
 MAX(uncharged_attempts) FILTER(WHERE window_kind='month')::bigint,
 MAX(window_id) FILTER(WHERE window_kind='week')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='week')::text,
 MAX(charged) FILTER(WHERE window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar),(SELECT daily_end FROM budget_calendar),
 (SELECT monthly_start FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar)%[6]s
 FROM applied GROUP BY %[4]s`, metaClause, totalDeltaClause, s.table, s.column, insertSelect, totalProjection)
}

func keyCustomWindowFromSQL(atParam string) string {
	return fmt.Sprintf(`FROM olp.api_keys_with_limits k
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(k.spend_reset_at, k.created_at),
  olp.parse_budget_duration_secs(k.effective_limits->>'budget_duration'),
  %s::timestamptz
 ) cw ON (k.effective_limits->>'total_cost_limit' IS NOT NULL)`, atParam)
}

func aggregateCustomWindowFromSQL(atParam string) string {
	return fmt.Sprintf(`FROM olp.aggregate_budget_accounts a
 LEFT JOIN olp.api_keys k ON k.id = a.api_key_id
 LEFT JOIN olp.installation inst ON inst.id = a.installation_id
 LEFT JOIN olp.organizations org ON org.id = a.organization_id
 LEFT JOIN olp.projects proj ON proj.id = a.project_id
 CROSS JOIN LATERAL (
  SELECT CASE
   WHEN a.upstream_model IS NOT NULL THEN k.policy->'model_limits'->a.upstream_model
   WHEN a.route_slug IS NOT NULL THEN k.policy->'route_limits'->a.route_slug
   WHEN a.installation_id IS NOT NULL THEN inst.budget_policy
   WHEN a.organization_id IS NOT NULL THEN org.budget_policy
   WHEN a.project_id IS NOT NULL AND a.attribution_key IS NULL THEN proj.budget_policy
   WHEN a.project_id IS NOT NULL AND a.attribution_key IS NOT NULL THEN proj.attribution_budgets->a.attribution_key->a.attribution_value
   ELSE NULL
  END AS lim
 ) cfg
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(a.spend_reset_at, k.spend_reset_at, a.total_anchor_at), a.created_at),
  olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
  %s::timestamptz
 ) cw ON (cfg.lim->>'total_cost_limit' IS NOT NULL)`, atParam)
}

func groupCustomWindowFromSQL(atParam string) string {
	return fmt.Sprintf(`FROM olp.budget_groups g
 LEFT JOIN olp.projects p ON p.id = g.project_id
 CROSS JOIN LATERAL (
  SELECT olp.effective_limits(to_jsonb(g.*), (p.limit_templates -> g.limit_template)) AS effective_limits
 ) el
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(g.spend_reset_at, g.total_anchor_at), g.created_at),
  olp.parse_budget_duration_secs(el.effective_limits->>'budget_duration'),
  %s::timestamptz
 ) cw ON (el.effective_limits->>'total_cost_limit' IS NOT NULL)`, atParam)
}

func endUserCustomWindowFromSQL(atParam string) string {
	return fmt.Sprintf(`FROM olp.end_user_accounts a
 LEFT JOIN olp.api_keys k ON k.id = a.api_key_id
 LEFT JOIN olp.projects p ON p.id = COALESCE(a.project_id, k.project_id)
 CROSS JOIN LATERAL (
  SELECT CASE
   WHEN a.api_key_id IS NOT NULL THEN k.policy->'end_user_policy'
   ELSE p.end_user_policy
  END AS ep
 ) src
 CROSS JOIN LATERAL (
  SELECT olp.effective_limits(
   COALESCE(src.ep->'overrides'->a.end_user_digest, src.ep->'defaults'),
   p.limit_templates->(src.ep->>'limit_template')
  ) AS lim
 ) cfg
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(a.spend_reset_at, a.total_anchor_at), a.created_at),
  olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
  %s::timestamptz
 ) cw ON (cfg.lim->>'total_cost_limit' IS NOT NULL)`, atParam)
}

var keyCostDeltaSQL = buildCostDeltaSQL(keyWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < k.spend_reset_at AS before_reset,
  (k.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+keyCustomWindowFromSQL("$6")+`
 WHERE k.id = $1::uuid
)`)

var groupCostDeltaSQL = buildCostDeltaSQL(groupWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < g.spend_reset_at AS before_reset,
  (el.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+groupCustomWindowFromSQL("$6")+`
 WHERE g.id = $1::uuid
)`)

var endUserCostDeltaSQL = buildCostDeltaSQL(endUserWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < a.spend_reset_at AS before_reset,
  (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+endUserCustomWindowFromSQL("$6")+`
 WHERE a.id = $1::uuid
)`)

var aggregateCostDeltaSQL = buildCostDeltaSQL(aggregateWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < COALESCE(a.spend_reset_at, k.spend_reset_at) AS before_reset,
  (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+aggregateCustomWindowFromSQL("$6")+`
 WHERE a.id = $1::uuid
)`)

func (s storage) pruneScope(scoped bool) string {
	if !scoped {
		return ""
	}
	return "($2::uuid IS NULL OR " + s.column + "=$2::uuid) AND "
}

func windowLowerBoundSQL(startCol string, clampReset bool) string {
	startExpr := "(SELECT " + startCol + " FROM budget_calendar)"
	if !clampReset {
		return startExpr
	}
	return "GREATEST(" + startExpr + ", COALESCE(a.spend_reset_at, '-infinity'::timestamptz))"
}

func reconcileTotalsCTE(withTotal bool) string {
	dailyStart := windowLowerBoundSQL("daily_start", withTotal)
	monthlyStart := windowLowerBoundSQL("monthly_start", withTotal)
	weeklyStart := windowLowerBoundSQL("weekly_start", withTotal)

	extraSelect := ""
	totalAccrued := ""
	totalCharged := ""
	extraGroupBy := ""
	if withTotal {
		extraSelect = ", a.has_total, a.total_id, a.total_start, a.total_end"
		totalAccrued = "\n  COALESCE(SUM(u.cost) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_accrued,"
		totalCharged = "\n  COALESCE(SUM(u.charge) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_charged,"
		extraGroupBy = ", a.has_total, a.total_id, a.total_start, a.total_end"
	}

	return fmt.Sprintf(`totals AS (
 SELECT a.id%[1]s,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= %[2]s AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= %[3]s AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= %[4]s AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_accrued,%[5]s
  COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at >= %[3]s AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS unpriced_attempts,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= %[2]s AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= %[3]s AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= %[4]s AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_charged,%[6]s
  COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at >= %[3]s AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS uncharged_attempts
 FROM accounts a LEFT JOIN usage u ON u.id=a.id GROUP BY a.id%[7]s
)`, extraSelect, dailyStart, monthlyStart, weeklyStart, totalAccrued, totalCharged, extraGroupBy)
}

func reconcilePrunedFilterSQL(s storage, withTotal bool) string {
	filter := `(window_kind='day' AND window_id<(SELECT daily_id FROM budget_calendar))` +
		` OR (window_kind='month' AND window_id<(SELECT monthly_id FROM budget_calendar))` +
		` OR (window_kind='week' AND window_id<(SELECT weekly_id FROM budget_calendar))`
	if !withTotal {
		return filter
	}
	return fmt.Sprintf(`%s OR (window_kind='total' AND EXISTS(SELECT 1 FROM accounts a WHERE a.id=%[2]s.%[3]s AND (NOT a.has_total OR %[2]s.window_id < a.total_id)))`, filter, s.table, s.column)
}

func reconcileDesiredRowsSQL(withTotal bool) string {
	rows := ` SELECT id,'day'::text AS window_kind,(SELECT daily_id FROM budget_calendar) AS window_id,daily_accrued AS accrued,0::bigint AS unpriced_attempts,daily_charged AS charged,0::bigint AS uncharged_attempts FROM totals
 UNION ALL
 SELECT id,'month',(SELECT monthly_id FROM budget_calendar),monthly_accrued,unpriced_attempts,monthly_charged,uncharged_attempts FROM totals
 UNION ALL SELECT id,'week',(SELECT weekly_id FROM budget_calendar),weekly_accrued,0,weekly_charged,0 FROM totals`
	if !withTotal {
		return rows
	}
	return rows + "\n UNION ALL SELECT id,'total',total_id,total_accrued,0,total_charged,0 FROM totals WHERE has_total"
}

func reconcileUpsertSQL(s storage) string {
	return fmt.Sprintf(` INSERT INTO %[1]s (%[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT id,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM desired
 ON CONFLICT (%[2]s,window_kind,window_id) DO UPDATE SET
  accrued=GREATEST(%[1]s.accrued,EXCLUDED.accrued),
  unpriced_attempts=GREATEST(%[1]s.unpriced_attempts,EXCLUDED.unpriced_attempts),
  charged=GREATEST(%[1]s.charged,EXCLUDED.charged),
  uncharged_attempts=GREATEST(%[1]s.uncharged_attempts,EXCLUDED.uncharged_attempts)
 RETURNING %[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts`, s.table, s.column)
}

func reconcileSelectSQL(s storage, withTotal bool) string {
	totalCols := ""
	fromClause := fmt.Sprintf("FROM reconciled r GROUP BY r.%[1]s ORDER BY r.%[1]s", s.column)
	if withTotal {
		totalCols = `,
 MAX(r.window_id) FILTER (WHERE r.window_kind='total')::bigint,
 MAX(r.accrued) FILTER (WHERE r.window_kind='total')::text,
 MAX(r.charged) FILTER (WHERE r.window_kind='total')::text,
 a.total_start, a.total_end, statement_timestamp()`
		fromClause = fmt.Sprintf("FROM reconciled r JOIN accounts a ON a.id=r.%[1]s GROUP BY r.%[1]s, a.total_start, a.total_end ORDER BY r.%[1]s", s.column)
	}
	return fmt.Sprintf(`SELECT r.%[1]s::text,(SELECT daily_id FROM budget_calendar),
 MAX(r.accrued) FILTER (WHERE r.window_kind='day')::text,MAX(r.charged) FILTER (WHERE r.window_kind='day')::text,(SELECT monthly_id FROM budget_calendar),
 MAX(r.accrued) FILTER (WHERE r.window_kind='month')::text,MAX(r.charged) FILTER (WHERE r.window_kind='month')::text,
 MAX(r.unpriced_attempts) FILTER (WHERE r.window_kind='month')::bigint,
 MAX(r.uncharged_attempts) FILTER (WHERE r.window_kind='month')::bigint,
 (SELECT weekly_id FROM budget_calendar),MAX(r.accrued) FILTER (WHERE r.window_kind='week')::text,MAX(r.charged) FILTER (WHERE r.window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar),(SELECT daily_end FROM budget_calendar),
 (SELECT monthly_start FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar)%[2]s
%[3]s`, s.column, totalCols, fromClause)
}

func reconcileCostWindowsSQL(s storage, scoped, withTotal bool, head string) string {
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
%[1]s, %[2]s, pruned AS (
 DELETE FROM %[3]s
 WHERE %[4]s(%[5]s) RETURNING 1
), desired AS (
%[6]s
), reconciled AS (
%[7]s
) %[8]s`, head, reconcileTotalsCTE(withTotal), s.table, s.pruneScope(scoped), reconcilePrunedFilterSQL(s, withTotal), reconcileDesiredRowsSQL(withTotal), reconcileUpsertSQL(s), reconcileSelectSQL(s, withTotal))
}

func keyReconciliationHead(scoped bool) string {
	scopeClause := ""
	if scoped {
		scopeClause = " AND ($2::uuid IS NULL OR k.id=$2::uuid)"
	}
	return `accounts AS (
  SELECT k.id, k.spend_reset_at,
         (k.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
         cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
  ` + keyCustomWindowFromSQL("$1") + `
  WHERE k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > $1::timestamptz)` + scopeClause + `
), usage AS (
  SELECT a.id, fact.observed_at,
         (COALESCE(fact.estimated_cost, 0)+fact.cache_budget_cost)::numeric AS cost,
         (COALESCE(fact.charge, 0)+fact.cache_budget_charge)::numeric AS charge,
         CASE WHEN fact.charge_status <> 'not_billable' AND fact.unpriced
              THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
         CASE WHEN fact.charge_status <> 'not_billable' AND fact.charge IS NULL
              THEN 1 ELSE 0 END::bigint AS uncharged_attempts
  FROM (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) fact
  JOIN accounts a ON a.id = fact.api_key_id OR a.id = fact.agent_principal_id
  WHERE fact.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
    AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
  UNION ALL
  SELECT a.id, hourly.budget_bucket,
         (COALESCE(hourly.estimated_cost, 0)+hourly.cache_budget_cost)::numeric,
         (COALESCE(hourly.charge, 0)+hourly.cache_budget_charge)::numeric,
         hourly.unpriced_attempt_count, hourly.uncharged_attempt_count
  FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly
  JOIN accounts a ON a.id = hourly.api_key_id OR a.id = hourly.agent_principal_id
  WHERE hourly.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
    AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
  UNION ALL
  SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
  FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='key' AND o.owner_id=a.id)
  WHERE d.kind IN ('tool','agent') AND d.state='settled'
    AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
    AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`
}

var reconciliationSnapshotsSQL = reconcileCostWindowsSQL(keyWindows, false, true, keyReconciliationHead(false))
var reconciliationKeySnapshotSQL = reconcileCostWindowsSQL(keyWindows, true, true, keyReconciliationHead(true))

var reconciliationGroupSnapshotsSQL = reconcileCostWindowsSQL(groupWindows, false, true, `accounts AS (
 SELECT g.id, g.spend_reset_at,
        (el.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+groupCustomWindowFromSQL("$1")+`
 WHERE $1::timestamptz IS NOT NULL AND g.retired_at IS NULL
   AND (el.effective_limits->>'daily_cost_limit' IS NOT NULL OR el.effective_limits->>'monthly_cost_limit' IS NOT NULL OR el.effective_limits->>'weekly_cost_limit' IS NOT NULL OR el.effective_limits->>'total_cost_limit' IS NOT NULL)
), usage AS (
 SELECT fact.budget_group_id AS id,fact.observed_at,(COALESCE(fact.estimated_cost,0)+fact.cache_budget_cost)::numeric AS cost,
   (COALESCE(fact.charge,0)+fact.cache_budget_charge)::numeric AS charge,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) fact JOIN accounts a ON a.id = fact.budget_group_id
 WHERE fact.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT hourly.budget_group_id AS id,hourly.budget_bucket,(COALESCE(hourly.estimated_cost,0)+hourly.cache_budget_cost)::numeric,(COALESCE(hourly.charge,0)+hourly.cache_budget_charge)::numeric,hourly.unpriced_attempt_count,hourly.uncharged_attempt_count
 FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly JOIN accounts a ON a.id = hourly.budget_group_id
 WHERE hourly.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`)

func aggregateOwnershipSQL(account, project, key, route, model, labels string) string {
	return fmt.Sprintf(`(%[1]s.installation_id IS NOT NULL OR
 %[1]s.organization_id=(SELECT organization_id FROM olp.projects WHERE id=%[2]s) OR
 (%[1]s.project_id=%[2]s AND (%[1]s.attribution_key IS NULL OR %[6]s->>%[1]s.attribution_key=%[1]s.attribution_value)) OR
 (%[1]s.api_key_id=%[3]s AND %[1]s.route_slug=%[4]s) OR
 (%[1]s.api_key_id=%[3]s AND %[1]s.upstream_model=%[5]s))`, account, project, key, route, model, labels)
}

var aggregateEventDeltasSQL = `WITH event_facts AS MATERIALIZED (
 SELECT * FROM olp.attempt_usage_facts WHERE event_id=$5::uuid AND ($6::uuid IS NULL OR attempt_id=$6::uuid) AND NOT budget_exempt
), subjects AS MATERIALIZED (
 SELECT ` + usageProjectSQL("f") + ` AS project_id,f.api_key_id,f.route_slug,f.upstream_model,` + aggregateFactLabelsSQL("f") + ` AS attribution FROM event_facts f
 UNION SELECT ` + budgetProjectSQL("NULLIF($1,'')::uuid", "$2::uuid", "$3") + `,NULLIF($1,'')::uuid,$3,NULLIF($7,''),$4::jsonb
), owners AS (
 SELECT id FROM olp.aggregate_budget_accounts WHERE installation_id IS NOT NULL
 UNION SELECT a.id FROM subjects s JOIN olp.projects p ON p.id=s.project_id
 JOIN olp.aggregate_budget_accounts a ON a.organization_id=p.organization_id
 UNION SELECT a.id FROM subjects s JOIN olp.aggregate_budget_accounts a ON a.project_id=s.project_id
 WHERE a.attribution_key IS NULL OR s.attribution->>a.attribution_key=a.attribution_value
 UNION SELECT a.id FROM subjects s JOIN olp.aggregate_budget_accounts a ON a.api_key_id=s.api_key_id AND a.route_slug=s.route_slug
 UNION SELECT a.id FROM subjects s JOIN olp.aggregate_budget_accounts a ON a.api_key_id=s.api_key_id AND a.upstream_model=s.upstream_model
) SELECT a.id::text,COALESCE(SUM(COALESCE(f.estimated_cost,0)+f.cache_budget_cost),0)::text,
 count(f.attempt_id) FILTER(WHERE f.charge_status<>'not_billable' AND f.unpriced),
 COALESCE(SUM(COALESCE(f.charge,0)+f.cache_budget_charge),0)::text,
 count(f.attempt_id) FILTER(WHERE f.charge_status<>'not_billable' AND f.charge IS NULL)
 FROM owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.id LEFT JOIN event_facts f ON ` +
	aggregateOwnershipSQL("a", usageProjectSQL("f"), "f.api_key_id", "f.route_slug", "f.upstream_model", aggregateFactLabelsSQL("f")) + `
 GROUP BY a.id ORDER BY a.id`

var aggregateSnapshotsSQL = reconcileCostWindowsSQL(aggregateWindows, true, true, `accounts AS (
 SELECT a.id, a.installation_id, a.organization_id, a.project_id, a.attribution_key, a.attribution_value,
        a.api_key_id, a.route_slug, a.upstream_model,
        COALESCE(a.spend_reset_at, k.spend_reset_at) AS spend_reset_at,
        (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+aggregateCustomWindowFromSQL("$1")+`
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), attempts AS MATERIALIZED (
 SELECT f.api_key_id,f.provider_id,f.route_slug,f.upstream_model,f.attribution,f.delegation_pair_digest,f.observed_at,
   (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f
 WHERE NOT f.budget_exempt
   AND f.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE((SELECT MIN(total_start) FROM accounts WHERE has_total),'infinity'::timestamptz))
   AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE((SELECT MAX(total_end) FROM accounts WHERE has_total),'-infinity'::timestamptz))
 UNION ALL
 SELECT h.api_key_id,h.provider_id,h.route_slug,h.upstream_model,h.attribution,h.delegation_pair_digest,h.budget_bucket,
   (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,
   h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h
 WHERE NOT h.budget_exempt
   AND h.bucket >= date_trunc('hour', LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE((SELECT MIN(total_start) FROM accounts WHERE has_total),'infinity'::timestamptz)), 'UTC')
   AND h.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE((SELECT MIN(total_start) FROM accounts WHERE has_total),'infinity'::timestamptz))
   AND h.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE((SELECT MAX(total_end) FROM accounts WHERE has_total),'-infinity'::timestamptz))
), resolved AS NOT MATERIALIZED (
 SELECT COALESCE(k.project_id,p.project_id,r.project_id) AS project_id,
        f.attribution,f.delegation_pair_digest,
        f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM attempts f
 LEFT JOIN olp.api_keys k ON k.id=f.api_key_id
 LEFT JOIN olp.providers p ON p.id=f.provider_id
 LEFT JOIN olp.routes r ON r.slug=f.route_slug
), project_accounts AS (
 SELECT id,project_id FROM accounts WHERE project_id IS NOT NULL AND attribution_key IS NULL
 UNION ALL
 SELECT a.id,p.id FROM accounts a JOIN olp.projects p ON p.organization_id=a.organization_id
), labeled AS MATERIALIZED (
 SELECT f.project_id,label.key,label.value,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM resolved f CROSS JOIN LATERAL jsonb_each_text(`+aggregateFactLabelsSQL("f")+`) label
 WHERE f.project_id IN (SELECT project_id FROM accounts WHERE attribution_key IS NOT NULL)
), usage AS (
 SELECT a.id,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM attempts f CROSS JOIN accounts a WHERE a.installation_id IS NOT NULL
 UNION ALL
 SELECT a.id,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM resolved f JOIN project_accounts a ON a.project_id=f.project_id
 UNION ALL
 SELECT a.id,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM labeled f JOIN accounts a ON a.project_id=f.project_id AND a.attribution_key=f.key AND a.attribution_value=f.value
 UNION ALL
 SELECT a.id,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM attempts f JOIN accounts a ON a.api_key_id=f.api_key_id AND a.route_slug=f.route_slug
 UNION ALL
 SELECT a.id,f.observed_at,f.cost,f.charge,f.unpriced_attempts,f.uncharged_attempts
 FROM attempts f JOIN accounts a ON a.api_key_id=f.api_key_id AND a.upstream_model=f.upstream_model
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`)

var endUserSnapshotsSQL = reconcileCostWindowsSQL(endUserWindows, true, true, `accounts AS (
 SELECT a.id, a.api_key_id, a.project_id, a.end_user_digest, a.spend_reset_at,
        (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 `+endUserCustomWindowFromSQL("$1")+`
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), usage AS (
 SELECT a.id,f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) f ON f.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=f.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND f.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) h ON h.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=h.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND h.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND h.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='end_user' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz))
   AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`)

const addSupplyCostDeltaSQL = `WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($4::timestamptz)),
deltas (window_kind,window_id,accrued,unpriced_attempts) AS (
 VALUES ('day'::text,(SELECT daily_id FROM budget_calendar),$2::text::numeric,0::bigint),
        ('month'::text,(SELECT monthly_id FROM budget_calendar),$2::text::numeric,$3::bigint),
 ('week'::text,(SELECT weekly_id FROM budget_calendar),$2::text::numeric,0::bigint)
), applied AS (
 INSERT INTO olp.supply_cost_windows (owner_id,window_kind,window_id,accrued,unpriced_attempts)
 SELECT $1::uuid,window_kind,window_id,accrued,unpriced_attempts FROM deltas
 ON CONFLICT (owner_id,window_kind,window_id) DO UPDATE SET
   accrued=olp.supply_cost_windows.accrued+EXCLUDED.accrued,
   unpriced_attempts=olp.supply_cost_windows.unpriced_attempts+EXCLUDED.unpriced_attempts
 RETURNING owner_id,window_kind,window_id,accrued,unpriced_attempts
) SELECT owner_id::text,
 MAX(window_id) FILTER (WHERE window_kind='day')::bigint,
 MAX(accrued) FILTER (WHERE window_kind='day')::text,
 MAX(window_id) FILTER (WHERE window_kind='month')::bigint,
 MAX(accrued) FILTER (WHERE window_kind='month')::text,
 MAX(unpriced_attempts) FILTER (WHERE window_kind='month')::bigint,
 MAX(window_id) FILTER(WHERE window_kind='week')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='week')::text
 , (SELECT daily_start FROM budget_calendar), (SELECT daily_end FROM budget_calendar), (SELECT monthly_start FROM budget_calendar), (SELECT monthly_end FROM budget_calendar), (SELECT weekly_start FROM budget_calendar), (SELECT weekly_end FROM budget_calendar)
FROM applied GROUP BY owner_id`

const supplySnapshotsSQL = `WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
pruned AS (
 DELETE FROM olp.supply_cost_windows
 WHERE (window_kind='day' AND window_id<(SELECT daily_id FROM budget_calendar)) OR (window_kind='month' AND window_id<(SELECT monthly_id FROM budget_calendar)) OR (window_kind='week' AND window_id<(SELECT weekly_id FROM budget_calendar)) RETURNING 1
), current AS (
 INSERT INTO olp.supply_cost_windows (owner_id,window_kind,window_id,accrued,unpriced_attempts)
 SELECT b.owner_id,w.kind,w.id,0,0 FROM olp.supply_budgets b
 CROSS JOIN (VALUES ('day'::text,(SELECT daily_id FROM budget_calendar)),('week'::text,(SELECT weekly_id FROM budget_calendar)),('month'::text,(SELECT monthly_id FROM budget_calendar))) AS w(kind,id)
 ON CONFLICT (owner_id,window_kind,window_id) DO UPDATE SET accrued=olp.supply_cost_windows.accrued
 RETURNING owner_id,window_kind,window_id,accrued,unpriced_attempts
) SELECT owner_id::text,(SELECT daily_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='day')::text,(SELECT monthly_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='month')::text,
 MAX(unpriced_attempts) FILTER (WHERE window_kind='month')::bigint,(SELECT weekly_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='week')::text
 , (SELECT daily_start FROM budget_calendar), (SELECT daily_end FROM budget_calendar), (SELECT monthly_start FROM budget_calendar), (SELECT monthly_end FROM budget_calendar), (SELECT weekly_start FROM budget_calendar), (SELECT weekly_end FROM budget_calendar)
FROM current GROUP BY owner_id ORDER BY owner_id`
