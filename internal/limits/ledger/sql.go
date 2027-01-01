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
		totalDeltaClause = "\n  UNION ALL\n  SELECT 'total'::text,total_id,CASE WHEN $6 >= total_start THEN $2::text::numeric ELSE 0 END,0::bigint,CASE WHEN $6 >= total_start THEN $4::text::numeric ELSE 0 END,0::bigint FROM total_meta WHERE has_total"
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
 LEFT JOIN olp.project_end_users eu ON eu.project_id = a.project_id AND eu.end_user_digest = a.end_user_digest
 CROSS JOIN LATERAL (
  SELECT olp.end_user_limits(
   CASE WHEN a.api_key_id IS NOT NULL THEN k.policy->'end_user_policy' ELSE p.end_user_policy END,
   a.end_user_digest, p.limit_templates, eu.limit_template, eu.limits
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

func prevCalendarCTE() string {
	return `prev_calendar AS MATERIALIZED (
 SELECT d.window_id AS prev_daily_id, d.start_at AS prev_daily_start, d.end_at AS prev_daily_end,
        w.window_id AS prev_weekly_id, w.start_at AS prev_weekly_start, w.end_at AS prev_weekly_end,
        m.window_id AS prev_monthly_id, m.start_at AS prev_monthly_start, m.end_at AS prev_monthly_end
 FROM budget_calendar bc
 CROSS JOIN LATERAL olp.budget_window('day', bc.daily_start - interval '1 second') d
 CROSS JOIN LATERAL olp.budget_window('week', bc.weekly_start - interval '1 second') w
 CROSS JOIN LATERAL olp.budget_window('month', bc.monthly_start - interval '1 second') m
)`
}

func prevWindowLowerBoundSQL(startCol string, clampReset bool) string {
	startExpr := "(SELECT " + startCol + " FROM prev_calendar)"
	if !clampReset {
		return startExpr
	}
	return "GREATEST(" + startExpr + ", COALESCE(a.spend_reset_at, '-infinity'::timestamptz))"
}

func reconcileTotalsCTE(withTotal bool) string {
	dailyStart := windowLowerBoundSQL("daily_start", withTotal)
	monthlyStart := windowLowerBoundSQL("monthly_start", withTotal)
	weeklyStart := windowLowerBoundSQL("weekly_start", withTotal)
	prevDailyStart := prevWindowLowerBoundSQL("prev_daily_start", withTotal)
	prevMonthlyStart := prevWindowLowerBoundSQL("prev_monthly_start", withTotal)
	prevWeeklyStart := prevWindowLowerBoundSQL("prev_weekly_start", withTotal)

	basisExpr := "CASE WHEN COALESCE(a.rollover_cfg->>'cost_basis','cost')='charge' THEN u.charge ELSE u.cost END"

	extraSelect := ", a.created_at, a.rollover_cfg, a.rollover_enabled"
	totalAccrued := ""
	totalCharged := ""
	prevTotalSpend := ""
	extraGroupBy := ", a.created_at, a.rollover_cfg, a.rollover_enabled"
	if withTotal {
		extraSelect += ", a.spend_reset_at, a.has_total, a.total_id, a.total_start, a.total_end, a.has_prev_total, a.prev_total_id, a.prev_total_start, a.prev_total_end"
		totalAccrued = "\n  COALESCE(SUM(u.cost) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_accrued,"
		totalCharged = "\n  COALESCE(SUM(u.charge) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_charged,"
		prevTotalSpend = ",\n  COALESCE(SUM(" + basisExpr + ") FILTER (WHERE a.rollover_enabled AND a.has_prev_total AND u.observed_at >= a.prev_total_start AND u.observed_at < a.prev_total_end),0) AS prev_total_spend"
		extraGroupBy += ", a.spend_reset_at, a.has_total, a.total_id, a.total_start, a.total_end, a.has_prev_total, a.prev_total_id, a.prev_total_start, a.prev_total_end"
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
  COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at >= %[3]s AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS uncharged_attempts,
  COALESCE(SUM(%[8]s) FILTER (WHERE a.rollover_enabled AND u.observed_at >= %[9]s AND u.observed_at < (SELECT prev_daily_end FROM prev_calendar)),0) AS prev_daily_spend,
  COALESCE(SUM(%[8]s) FILTER (WHERE a.rollover_enabled AND u.observed_at >= %[10]s AND u.observed_at < (SELECT prev_monthly_end FROM prev_calendar)),0) AS prev_monthly_spend,
  COALESCE(SUM(%[8]s) FILTER (WHERE a.rollover_enabled AND u.observed_at >= %[11]s AND u.observed_at < (SELECT prev_weekly_end FROM prev_calendar)),0) AS prev_weekly_spend%[12]s
 FROM accounts a LEFT JOIN usage u ON u.id=a.id GROUP BY a.id%[7]s
)`, extraSelect, dailyStart, monthlyStart, weeklyStart, totalAccrued, totalCharged, extraGroupBy, basisExpr, prevDailyStart, prevMonthlyStart, prevWeeklyStart, prevTotalSpend)
}

func reconcileRolloverCTEs(withTotal bool) string {
	resetCond := func(startCol string) string {
		if !withTotal {
			return "t.created_at < (SELECT " + startCol + " FROM budget_calendar)"
		}
		return "t.created_at < (SELECT " + startCol + " FROM budget_calendar) AND COALESCE(t.spend_reset_at, '-infinity'::timestamptz) < (SELECT " + startCol + " FROM budget_calendar)"
	}

	totalJoin := ""
	totalCols := ""
	totalSaveUnion := ""
	totalPruneFilter := ""
	if withTotal {
		totalJoin = `
 LEFT JOIN olp.budget_window_rollovers pt ON pt.owner_id=t.id AND pt.window_kind='total' AND pt.window_id=t.prev_total_id
 LEFT JOIN LATERAL olp.compute_window_rollover(
   CASE WHEN t.has_prev_total THEN (t.rollover_cfg->>'total_cost_limit')::numeric ELSE NULL END,
   t.prev_total_spend, pt.rollover_debt, pt.rollover_credit,
   COALESCE((t.rollover_cfg->>'rollover_overspend')::boolean, false),
   (t.rollover_cfg->>'rollover_unused_cap')::numeric
 ) rt ON true`
		totalCols = `,
  COALESCE(rt.rollover_debt, 0) AS total_debt,
  COALESCE(rt.rollover_credit, 0) AS total_credit`
		totalSaveUnion = `
 UNION ALL
 SELECT rc.id, 'total'::text, t.total_id, rc.total_debt, rc.total_credit FROM rollover_calc rc JOIN totals t ON t.id=rc.id WHERE t.has_total`
		totalPruneFilter = ` OR (r.window_kind='total' AND (NOT a.has_total OR (a.has_prev_total AND r.window_id < a.prev_total_id) OR (NOT a.has_prev_total AND r.window_id < a.total_id)))`
	}

	return fmt.Sprintf(`rollover_calc AS (
 SELECT t.id,
  COALESCE(rd.rollover_debt, 0) AS daily_debt,
  COALESCE(rd.rollover_credit, 0) AS daily_credit,
  COALESCE(rw.rollover_debt, 0) AS weekly_debt,
  COALESCE(rw.rollover_credit, 0) AS weekly_credit,
  COALESCE(rm.rollover_debt, 0) AS monthly_debt,
  COALESCE(rm.rollover_credit, 0) AS monthly_credit%[1]s
 FROM totals t
 LEFT JOIN olp.budget_window_rollovers pd ON pd.owner_id=t.id AND pd.window_kind='day' AND pd.window_id=(SELECT prev_daily_id FROM prev_calendar)
 LEFT JOIN olp.budget_window_rollovers pw ON pw.owner_id=t.id AND pw.window_kind='week' AND pw.window_id=(SELECT prev_weekly_id FROM prev_calendar)
 LEFT JOIN olp.budget_window_rollovers pm ON pm.owner_id=t.id AND pm.window_kind='month' AND pm.window_id=(SELECT prev_monthly_id FROM prev_calendar)
 LEFT JOIN LATERAL olp.compute_window_rollover(
   CASE WHEN %[2]s THEN (t.rollover_cfg->>'daily_cost_limit')::numeric ELSE NULL END,
   t.prev_daily_spend, pd.rollover_debt, pd.rollover_credit,
   COALESCE((t.rollover_cfg->>'rollover_overspend')::boolean, false),
   (t.rollover_cfg->>'rollover_unused_cap')::numeric
 ) rd ON true
 LEFT JOIN LATERAL olp.compute_window_rollover(
   CASE WHEN %[3]s THEN (t.rollover_cfg->>'weekly_cost_limit')::numeric ELSE NULL END,
   t.prev_weekly_spend, pw.rollover_debt, pw.rollover_credit,
   COALESCE((t.rollover_cfg->>'rollover_overspend')::boolean, false),
   (t.rollover_cfg->>'rollover_unused_cap')::numeric
 ) rw ON true
 LEFT JOIN LATERAL olp.compute_window_rollover(
   CASE WHEN %[4]s THEN (t.rollover_cfg->>'monthly_cost_limit')::numeric ELSE NULL END,
   t.prev_monthly_spend, pm.rollover_debt, pm.rollover_credit,
   COALESCE((t.rollover_cfg->>'rollover_overspend')::boolean, false),
   (t.rollover_cfg->>'rollover_unused_cap')::numeric
 ) rm ON true%[5]s
 WHERE t.rollover_enabled
), rollover_saved AS (
 INSERT INTO olp.budget_window_rollovers (owner_id, window_kind, window_id, rollover_debt, rollover_credit, updated_at)
 SELECT owner_id, window_kind, window_id, rollover_debt, rollover_credit, now() FROM (
  SELECT id AS owner_id, 'day'::text AS window_kind, (SELECT daily_id FROM budget_calendar) AS window_id, daily_debt AS rollover_debt, daily_credit AS rollover_credit FROM rollover_calc
  UNION ALL
  SELECT id, 'week'::text, (SELECT weekly_id FROM budget_calendar), weekly_debt, weekly_credit FROM rollover_calc
  UNION ALL
  SELECT id, 'month'::text, (SELECT monthly_id FROM budget_calendar), monthly_debt, monthly_credit FROM rollover_calc%[6]s
 ) rows
 ON CONFLICT (owner_id, window_kind, window_id) DO UPDATE SET
  rollover_debt=EXCLUDED.rollover_debt,
  rollover_credit=EXCLUDED.rollover_credit,
  updated_at=now()
 RETURNING 1
), pruned_rollovers AS (
 DELETE FROM olp.budget_window_rollovers r
 USING accounts a
 WHERE r.owner_id=a.id AND (
  NOT a.rollover_enabled OR (r.window_kind='day' AND r.window_id < (SELECT prev_daily_id FROM prev_calendar))
  OR (r.window_kind='week' AND r.window_id < (SELECT prev_weekly_id FROM prev_calendar))
  OR (r.window_kind='month' AND r.window_id < (SELECT prev_monthly_id FROM prev_calendar))%[7]s
 ) RETURNING 1
)`, totalCols, resetCond("daily_start"), resetCond("weekly_start"), resetCond("monthly_start"), totalJoin, totalSaveUnion, totalPruneFilter)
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
	rows := ` SELECT t.id,'day'::text AS window_kind,(SELECT daily_id FROM budget_calendar) AS window_id,
  t.daily_accrued + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')<>'charge' THEN COALESCE(rc.daily_debt,0) ELSE 0 END AS accrued,
  0::bigint AS unpriced_attempts,
  t.daily_charged + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')='charge' THEN COALESCE(rc.daily_debt,0) ELSE 0 END AS charged,
  0::bigint AS uncharged_attempts
 FROM totals t LEFT JOIN rollover_calc rc ON rc.id=t.id
 UNION ALL
 SELECT t.id,'month',(SELECT monthly_id FROM budget_calendar),
  t.monthly_accrued + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')<>'charge' THEN COALESCE(rc.monthly_debt,0) ELSE 0 END,
  t.unpriced_attempts,
  t.monthly_charged + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')='charge' THEN COALESCE(rc.monthly_debt,0) ELSE 0 END,
  t.uncharged_attempts
 FROM totals t LEFT JOIN rollover_calc rc ON rc.id=t.id
 UNION ALL
 SELECT t.id,'week',(SELECT weekly_id FROM budget_calendar),
  t.weekly_accrued + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')<>'charge' THEN COALESCE(rc.weekly_debt,0) ELSE 0 END,
  0,
  t.weekly_charged + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')='charge' THEN COALESCE(rc.weekly_debt,0) ELSE 0 END,
  0
 FROM totals t LEFT JOIN rollover_calc rc ON rc.id=t.id`
	if !withTotal {
		return rows
	}
	return rows + `
 UNION ALL
 SELECT t.id,'total',t.total_id,
  t.total_accrued + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')<>'charge' THEN COALESCE(rc.total_debt,0) ELSE 0 END,
  0,
  t.total_charged + CASE WHEN COALESCE(t.rollover_cfg->>'cost_basis','cost')='charge' THEN COALESCE(rc.total_debt,0) ELSE 0 END,
  0
 FROM totals t LEFT JOIN rollover_calc rc ON rc.id=t.id WHERE t.has_total`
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
	totalCols := `,
 COALESCE(rc.daily_credit,0)::text,COALESCE(rc.monthly_credit,0)::text,COALESCE(rc.weekly_credit,0)::text,
 COALESCE(a.rollover_cfg->>'cost_basis','cost')`
	fromClause := fmt.Sprintf("FROM reconciled r JOIN accounts a ON a.id=r.%[1]s LEFT JOIN rollover_calc rc ON rc.id=r.%[1]s GROUP BY r.%[1]s, a.rollover_cfg, rc.daily_credit, rc.monthly_credit, rc.weekly_credit ORDER BY r.%[1]s", s.column)
	if withTotal {
		totalCols = `,
 MAX(r.window_id) FILTER (WHERE r.window_kind='total')::bigint,
 MAX(r.accrued) FILTER (WHERE r.window_kind='total')::text,
 MAX(r.charged) FILTER (WHERE r.window_kind='total')::text,
 a.total_start, a.total_end, statement_timestamp(),
 COALESCE(rc.daily_credit,0)::text,COALESCE(rc.monthly_credit,0)::text,COALESCE(rc.weekly_credit,0)::text,COALESCE(rc.total_credit,0)::text,
 COALESCE(a.rollover_cfg->>'cost_basis','cost')`
		fromClause = fmt.Sprintf("FROM reconciled r JOIN accounts a ON a.id=r.%[1]s LEFT JOIN rollover_calc rc ON rc.id=r.%[1]s GROUP BY r.%[1]s, a.total_start, a.total_end, a.rollover_cfg, rc.daily_credit, rc.monthly_credit, rc.weekly_credit, rc.total_credit ORDER BY r.%[1]s", s.column)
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
%[1]s,
%[2]s, %[3]s, %[4]s, pruned AS (
 DELETE FROM %[5]s
 WHERE %[6]s(%[7]s) RETURNING 1
), desired AS (
%[8]s
), reconciled AS (
%[9]s
) %[10]s`, prevCalendarCTE(), head, reconcileTotalsCTE(withTotal), reconcileRolloverCTEs(withTotal), s.table, s.pruneScope(scoped), reconcilePrunedFilterSQL(s, withTotal), reconcileDesiredRowsSQL(withTotal), reconcileUpsertSQL(s), reconcileSelectSQL(s, withTotal))
}

func reconcileUsageLowerBoundSQL(withTotal bool) string {
	if withTotal {
		return `CASE WHEN a.rollover_enabled THEN LEAST((SELECT prev_daily_start FROM prev_calendar),(SELECT prev_monthly_start FROM prev_calendar),(SELECT prev_weekly_start FROM prev_calendar),COALESCE(a.total_start,'infinity'::timestamptz),COALESCE(a.prev_total_start,'infinity'::timestamptz)) ELSE LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE(a.total_start,'infinity'::timestamptz)) END`
	}
	return `CASE WHEN a.rollover_enabled THEN LEAST((SELECT prev_daily_start FROM prev_calendar),(SELECT prev_monthly_start FROM prev_calendar),(SELECT prev_weekly_start FROM prev_calendar)) ELSE LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) END`
}

func keyReconciliationHead(scoped bool) string {
	scopeClause := ""
	if scoped {
		scopeClause = " AND ($2::uuid IS NULL OR k.id=$2::uuid)"
	}
	lowerBound := reconcileUsageLowerBoundSQL(true)
	return `accounts AS (
  SELECT k.id, k.created_at, k.effective_limits AS rollover_cfg,
         (COALESCE((k.effective_limits->>'rollover_overspend')::boolean, false) OR (k.effective_limits->>'rollover_unused_cap' IS NOT NULL)) AS rollover_enabled,
         k.spend_reset_at,
         (k.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
         cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end,
          (pcw.window_id IS NOT NULL) AS has_prev_total,
         pcw.window_id AS prev_total_id, pcw.start_at AS prev_total_start, pcw.end_at AS prev_total_end
  ` + keyCustomWindowFromSQL("$1") + `
  LEFT JOIN LATERAL olp.custom_budget_window(
    COALESCE(k.spend_reset_at, k.created_at),
    olp.parse_budget_duration_secs(k.effective_limits->>'budget_duration'),
    cw.start_at - interval '1 second'
  ) pcw ON (k.effective_limits->>'total_cost_limit' IS NOT NULL AND k.effective_limits->>'budget_duration' IS NOT NULL AND pcw.window_id < cw.window_id)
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
  WHERE fact.observed_at >= ` + lowerBound + `
    AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
  UNION ALL
  SELECT a.id, hourly.budget_bucket,
         (COALESCE(hourly.estimated_cost, 0)+hourly.cache_budget_cost)::numeric,
         (COALESCE(hourly.charge, 0)+hourly.cache_budget_charge)::numeric,
         hourly.unpriced_attempt_count, hourly.uncharged_attempt_count
  FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly
  JOIN accounts a ON a.id = hourly.api_key_id OR a.id = hourly.agent_principal_id
  WHERE hourly.budget_bucket >= ` + lowerBound + `
    AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
  UNION ALL
  SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
  FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='key' AND o.owner_id=a.id)
  WHERE d.kind IN ('tool','agent') AND d.state='settled'
    AND d.closed_at >= ` + lowerBound + `
    AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`
}

var reconciliationSnapshotsSQL = reconcileCostWindowsSQL(keyWindows, false, true, keyReconciliationHead(false))
var reconciliationKeySnapshotSQL = reconcileCostWindowsSQL(keyWindows, true, true, keyReconciliationHead(true))

func groupReconciliationHead(scoped bool) string {
	// Background reconciliation visits only cost-limited groups. A scoped read
	// must also cover a group that has only rate limits for now, or a reset
	// would leave its old spend in Valkey.
	scopeClause := ` AND (el.effective_limits->>'daily_cost_limit' IS NOT NULL OR el.effective_limits->>'monthly_cost_limit' IS NOT NULL OR el.effective_limits->>'weekly_cost_limit' IS NOT NULL OR el.effective_limits->>'total_cost_limit' IS NOT NULL)`
	if scoped {
		scopeClause = " AND ($2::uuid IS NULL OR g.id=$2::uuid)"
	}
	return `accounts AS (
 SELECT g.id, g.spend_reset_at,
        (el.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end,
        g.created_at, el.effective_limits AS rollover_cfg,
        (COALESCE((el.effective_limits->>'rollover_overspend')::boolean,false) OR el.effective_limits->>'rollover_unused_cap' IS NOT NULL) AS rollover_enabled,
         (pcw.window_id IS NOT NULL) AS has_prev_total,
        pcw.window_id AS prev_total_id, pcw.start_at AS prev_total_start, pcw.end_at AS prev_total_end
 ` + groupCustomWindowFromSQL("$1") + `
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(g.spend_reset_at, g.total_anchor_at), g.created_at),
  olp.parse_budget_duration_secs(el.effective_limits->>'budget_duration'),
  cw.start_at - interval '1 second'
 ) pcw ON (el.effective_limits->>'budget_duration' IS NOT NULL AND pcw.window_id < cw.window_id)
 WHERE $1::timestamptz IS NOT NULL AND g.retired_at IS NULL` + scopeClause + `
), usage AS (
 SELECT fact.budget_group_id AS id,fact.observed_at,(COALESCE(fact.estimated_cost,0)+fact.cache_budget_cost)::numeric AS cost,
   (COALESCE(fact.charge,0)+fact.cache_budget_charge)::numeric AS charge,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) fact JOIN accounts a ON a.id = fact.budget_group_id
 WHERE fact.observed_at >= ` + reconcileUsageLowerBoundSQL(true) + `
   AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT hourly.budget_group_id AS id,hourly.budget_bucket,(COALESCE(hourly.estimated_cost,0)+hourly.cache_budget_cost)::numeric,(COALESCE(hourly.charge,0)+hourly.cache_budget_charge)::numeric,hourly.unpriced_attempt_count,hourly.uncharged_attempt_count
 FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly JOIN accounts a ON a.id = hourly.budget_group_id
 WHERE hourly.budget_bucket >= ` + reconcileUsageLowerBoundSQL(true) + `
   AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= ` + reconcileUsageLowerBoundSQL(true) + `
   AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`
}

var reconciliationGroupSnapshotsSQL = reconcileCostWindowsSQL(groupWindows, false, true, groupReconciliationHead(false))
var reconciliationGroupSnapshotSQL = reconcileCostWindowsSQL(groupWindows, true, true, groupReconciliationHead(true))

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

const aggregateAttemptsLowerBoundSQL = `CASE WHEN EXISTS (SELECT 1 FROM accounts WHERE rollover_enabled) THEN LEAST((SELECT prev_daily_start FROM prev_calendar),(SELECT prev_monthly_start FROM prev_calendar),(SELECT prev_weekly_start FROM prev_calendar),COALESCE((SELECT MIN(total_start) FROM accounts WHERE has_total),'infinity'::timestamptz),COALESCE((SELECT MIN(prev_total_start) FROM accounts WHERE has_prev_total),'infinity'::timestamptz)) ELSE LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar),COALESCE((SELECT MIN(total_start) FROM accounts WHERE has_total),'infinity'::timestamptz)) END`

var aggregateSnapshotsSQL = reconcileCostWindowsSQL(aggregateWindows, true, true, `accounts AS (
 SELECT a.id, a.created_at, cfg.lim AS rollover_cfg,
        (COALESCE((cfg.lim->>'rollover_overspend')::boolean, false) OR (cfg.lim->>'rollover_unused_cap' IS NOT NULL)) AS rollover_enabled,
        a.installation_id, a.organization_id, a.project_id, a.attribution_key, a.attribution_value,
        a.api_key_id, a.route_slug, a.upstream_model,
        COALESCE(a.spend_reset_at, k.spend_reset_at) AS spend_reset_at,
        (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end,
         (pcw.window_id IS NOT NULL) AS has_prev_total,
        pcw.window_id AS prev_total_id, pcw.start_at AS prev_total_start, pcw.end_at AS prev_total_end
 `+aggregateCustomWindowFromSQL("$1")+`
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(a.spend_reset_at, k.spend_reset_at, a.total_anchor_at),a.created_at),
  olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
  cw.start_at - interval '1 second'
 ) pcw ON (cfg.lim->>'total_cost_limit' IS NOT NULL AND cfg.lim->>'budget_duration' IS NOT NULL AND pcw.window_id < cw.window_id)
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), attempts AS MATERIALIZED (
 SELECT f.api_key_id,f.provider_id,f.route_slug,f.upstream_model,f.attribution,f.delegation_pair_digest,f.observed_at,
   (COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM olp.attempt_usage_facts f
 WHERE NOT f.budget_exempt
   AND f.observed_at >= `+aggregateAttemptsLowerBoundSQL+`
   AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE((SELECT MAX(total_end) FROM accounts WHERE has_total),'-infinity'::timestamptz))
 UNION ALL
 SELECT h.api_key_id,h.provider_id,h.route_slug,h.upstream_model,h.attribution,h.delegation_pair_digest,h.budget_bucket,
   (COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,
   h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM olp.attempt_usage_hourly h
 WHERE NOT h.budget_exempt
   AND h.bucket >= date_trunc('hour', `+aggregateAttemptsLowerBoundSQL+`, 'UTC')
   AND h.budget_bucket >= `+aggregateAttemptsLowerBoundSQL+`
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
   AND d.closed_at >= `+reconcileUsageLowerBoundSQL(true)+`
   AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
)`)

var endUserSnapshotsSQL = reconcileCostWindowsSQL(endUserWindows, true, true, `accounts AS (
 SELECT a.id, a.api_key_id, a.project_id, a.end_user_digest, a.spend_reset_at,
        (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end,
        a.created_at, cfg.lim AS rollover_cfg,
        (COALESCE((cfg.lim->>'rollover_overspend')::boolean,false) OR cfg.lim->>'rollover_unused_cap' IS NOT NULL) AS rollover_enabled,
         (pcw.window_id IS NOT NULL) AS has_prev_total,
        pcw.window_id AS prev_total_id, pcw.start_at AS prev_total_start, pcw.end_at AS prev_total_end
 `+endUserCustomWindowFromSQL("$1")+`
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(GREATEST(a.spend_reset_at, a.total_anchor_at), a.created_at),
  olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
  cw.start_at - interval '1 second'
 ) pcw ON (cfg.lim->>'budget_duration' IS NOT NULL AND pcw.window_id < cw.window_id)
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), usage AS (
 SELECT a.id,f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) f ON f.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=f.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND f.observed_at >= `+reconcileUsageLowerBoundSQL(true)+`
   AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) h ON h.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=h.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND h.budget_bucket >= `+reconcileUsageLowerBoundSQL(true)+`
   AND h.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),COALESCE(a.total_end,'-infinity'::timestamptz))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='end_user' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= `+reconcileUsageLowerBoundSQL(true)+`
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
