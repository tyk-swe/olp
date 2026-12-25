package ledger

import "fmt"

type storage struct{ table, column string }

var (
	keyWindows       = storage{"olp.api_key_cost_windows", "api_key_id"}
	groupWindows     = storage{"olp.budget_group_cost_windows", "budget_group_id"}
	endUserWindows   = storage{"olp.end_user_cost_windows", "account_id"}
	aggregateWindows = storage{"olp.aggregate_cost_windows", "account_id"}
)

func costDeltaSQL(s storage) string {
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($6::timestamptz)),
 deltas (window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts) AS (
 VALUES ('day'::text,(SELECT daily_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint),
 ('month'::text,(SELECT monthly_id FROM budget_calendar),$2::text::numeric,$3::bigint,$4::text::numeric,$5::bigint),
 ('week'::text,(SELECT weekly_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint)
 ), applied AS (
 INSERT INTO %[1]s (%[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT $1::uuid,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM deltas
 ON CONFLICT (%[2]s,window_kind,window_id) DO UPDATE SET
 accrued=%[1]s.accrued+EXCLUDED.accrued,
 unpriced_attempts=%[1]s.unpriced_attempts+EXCLUDED.unpriced_attempts,
 charged=%[1]s.charged+EXCLUDED.charged,
 uncharged_attempts=%[1]s.uncharged_attempts+EXCLUDED.uncharged_attempts
 RETURNING %[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
 ) SELECT %[2]s::text,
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
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar)
 FROM applied GROUP BY %[2]s`, s.table, s.column)
}

func costDeltaWithTotalSQL(s storage, totalMetaCTE string) string {
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($6::timestamptz)),
 %[3]s,
 deltas (window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts) AS (
  SELECT 'day'::text,(SELECT daily_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint
  UNION ALL
  SELECT 'month'::text,(SELECT monthly_id FROM budget_calendar),$2::text::numeric,$3::bigint,$4::text::numeric,$5::bigint
  UNION ALL
  SELECT 'week'::text,(SELECT weekly_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint
  UNION ALL
  SELECT 'total'::text,total_id,$2::text::numeric,0::bigint,$4::text::numeric,0::bigint FROM total_meta WHERE has_total
 ), applied AS (
 INSERT INTO %[1]s (%[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 -- Late delivery still returns balances so the request's reservation can be released.
 SELECT $1::uuid,window_kind,window_id,
  CASE WHEN before_reset THEN 0 ELSE accrued END,
  CASE WHEN before_reset THEN 0 ELSE unpriced_attempts END,
  CASE WHEN before_reset THEN 0 ELSE charged END,
  CASE WHEN before_reset THEN 0 ELSE uncharged_attempts END
 FROM deltas CROSS JOIN total_meta
 ON CONFLICT (%[2]s,window_kind,window_id) DO UPDATE SET
 accrued=%[1]s.accrued+EXCLUDED.accrued,
 unpriced_attempts=%[1]s.unpriced_attempts+EXCLUDED.unpriced_attempts,
 charged=%[1]s.charged+EXCLUDED.charged,
 uncharged_attempts=%[1]s.uncharged_attempts+EXCLUDED.uncharged_attempts
 RETURNING %[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
 ) SELECT %[2]s::text,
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
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),
 MAX(window_id) FILTER(WHERE window_kind='total')::bigint,
 MAX(accrued) FILTER(WHERE window_kind='total')::text,
 MAX(charged) FILTER(WHERE window_kind='total')::text,
 (SELECT total_start FROM total_meta),(SELECT total_end FROM total_meta),NULL::timestamptz
 FROM applied GROUP BY %[2]s`, s.table, s.column, totalMetaCTE)
}

var keyCostDeltaSQL = costDeltaWithTotalSQL(keyWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < k.spend_reset_at AS before_reset,
  (k.effective_limits->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 FROM olp.api_keys_with_limits k
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(k.spend_reset_at, k.created_at),
  olp.parse_budget_duration_secs(k.effective_limits->>'budget_duration'),
  $6::timestamptz
 ) cw ON (k.effective_limits->>'total_cost_limit' IS NOT NULL)
 WHERE k.id = $1::uuid
)`)

var aggregateCostDeltaSQL = costDeltaWithTotalSQL(aggregateWindows, `total_meta AS MATERIALIZED (
 SELECT $6::timestamptz < COALESCE(a.spend_reset_at, k.spend_reset_at) AS before_reset,
  (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
  cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 FROM olp.aggregate_budget_accounts a
 LEFT JOIN olp.api_keys k ON k.id = a.api_key_id
 CROSS JOIN LATERAL (
  SELECT CASE
   WHEN a.upstream_model IS NOT NULL THEN k.policy->'model_limits'->a.upstream_model
   WHEN a.route_slug IS NOT NULL THEN k.policy->'route_limits'->a.route_slug
   ELSE NULL
  END AS lim
 ) cfg
 LEFT JOIN LATERAL olp.custom_budget_window(
  COALESCE(a.spend_reset_at, k.spend_reset_at, a.created_at),
  olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
  $6::timestamptz
 ) cw ON (cfg.lim->>'total_cost_limit' IS NOT NULL)
 WHERE a.id = $1::uuid
)`)

func (s storage) pruneScope(scoped bool) string {
	if !scoped {
		return ""
	}
	return "($2::uuid IS NULL OR " + s.column + "=$2::uuid) AND "
}

func reconcileCostWindowsSQL(s storage, scoped bool, head string) string {
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
%[4]s, totals AS (
 SELECT a.id,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= (SELECT daily_start FROM budget_calendar) AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= (SELECT monthly_start FROM budget_calendar) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= (SELECT weekly_start FROM budget_calendar) AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_accrued,
  COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at >= (SELECT monthly_start FROM budget_calendar) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS unpriced_attempts,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= (SELECT daily_start FROM budget_calendar) AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= (SELECT monthly_start FROM budget_calendar) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= (SELECT weekly_start FROM budget_calendar) AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_charged,
  COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at >= (SELECT monthly_start FROM budget_calendar) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS uncharged_attempts
 FROM accounts a LEFT JOIN usage u ON u.id=a.id GROUP BY a.id
), pruned AS (
 DELETE FROM %[1]s
 WHERE %[3]s((window_kind='day' AND window_id<(SELECT daily_id FROM budget_calendar)) OR (window_kind='month' AND window_id<(SELECT monthly_id FROM budget_calendar)) OR (window_kind='week' AND window_id<(SELECT weekly_id FROM budget_calendar))) RETURNING 1
), desired AS (
 SELECT id,'day'::text AS window_kind,(SELECT daily_id FROM budget_calendar) AS window_id,daily_accrued AS accrued,0::bigint AS unpriced_attempts,daily_charged AS charged,0::bigint AS uncharged_attempts FROM totals
 UNION ALL
 SELECT id,'month',(SELECT monthly_id FROM budget_calendar),monthly_accrued,unpriced_attempts,monthly_charged,uncharged_attempts FROM totals
 UNION ALL SELECT id,'week',(SELECT weekly_id FROM budget_calendar),weekly_accrued,0,weekly_charged,0 FROM totals
), reconciled AS (
 INSERT INTO %[1]s (%[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT id,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM desired
 ON CONFLICT (%[2]s,window_kind,window_id) DO UPDATE SET
  accrued=GREATEST(%[1]s.accrued,EXCLUDED.accrued),
  unpriced_attempts=GREATEST(%[1]s.unpriced_attempts,EXCLUDED.unpriced_attempts),
  charged=GREATEST(%[1]s.charged,EXCLUDED.charged),
  uncharged_attempts=GREATEST(%[1]s.uncharged_attempts,EXCLUDED.uncharged_attempts)
 RETURNING %[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
) SELECT %[2]s::text,(SELECT daily_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='day')::text,MAX(charged) FILTER (WHERE window_kind='day')::text,(SELECT monthly_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='month')::text,MAX(charged) FILTER (WHERE window_kind='month')::text,
 MAX(unpriced_attempts) FILTER (WHERE window_kind='month')::bigint,
 MAX(uncharged_attempts) FILTER (WHERE window_kind='month')::bigint,
 (SELECT weekly_id FROM budget_calendar),MAX(accrued) FILTER (WHERE window_kind='week')::text,MAX(charged) FILTER (WHERE window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar),(SELECT daily_end FROM budget_calendar),
 (SELECT monthly_start FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar)
FROM reconciled GROUP BY %[2]s ORDER BY %[2]s`, s.table, s.column, s.pruneScope(scoped), head)
}

func reconcileCostWindowsWithTotalSQL(s storage, scoped bool, head string) string {
	return fmt.Sprintf(`WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
%[4]s, totals AS (
 SELECT a.id, a.has_total, a.total_id, a.total_start, a.total_end,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= GREATEST((SELECT daily_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= GREATEST((SELECT monthly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE u.observed_at >= GREATEST((SELECT weekly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_accrued,
  COALESCE(SUM(u.cost) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_accrued,
  COALESCE(SUM(u.unpriced_attempts) FILTER (WHERE u.observed_at >= GREATEST((SELECT monthly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS unpriced_attempts,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= GREATEST((SELECT daily_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT daily_end FROM budget_calendar)),0) AS daily_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= GREATEST((SELECT monthly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0) AS monthly_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE u.observed_at >= GREATEST((SELECT weekly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT weekly_end FROM budget_calendar)),0) AS weekly_charged,
  COALESCE(SUM(u.charge) FILTER (WHERE a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end),0) AS total_charged,
  COALESCE(SUM(u.uncharged_attempts) FILTER (WHERE u.observed_at >= GREATEST((SELECT monthly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz)) AND u.observed_at < (SELECT monthly_end FROM budget_calendar)),0)::bigint AS uncharged_attempts
 FROM accounts a LEFT JOIN usage u ON u.id=a.id GROUP BY a.id, a.has_total, a.total_id, a.total_start, a.total_end
), pruned AS (
 DELETE FROM %[1]s
 WHERE %[3]s(
  (window_kind='day' AND window_id<(SELECT daily_id FROM budget_calendar))
  OR (window_kind='month' AND window_id<(SELECT monthly_id FROM budget_calendar))
  OR (window_kind='week' AND window_id<(SELECT weekly_id FROM budget_calendar))
  OR (window_kind='total' AND EXISTS(SELECT 1 FROM accounts a WHERE a.id=%[1]s.%[2]s AND (NOT a.has_total OR %[1]s.window_id < a.total_id)))
 ) RETURNING 1
), desired AS (
 SELECT id,'day'::text AS window_kind,(SELECT daily_id FROM budget_calendar) AS window_id,daily_accrued AS accrued,0::bigint AS unpriced_attempts,daily_charged AS charged,0::bigint AS uncharged_attempts FROM totals
 UNION ALL
 SELECT id,'month',(SELECT monthly_id FROM budget_calendar),monthly_accrued,unpriced_attempts,monthly_charged,uncharged_attempts FROM totals
 UNION ALL SELECT id,'week',(SELECT weekly_id FROM budget_calendar),weekly_accrued,0,weekly_charged,0 FROM totals
 UNION ALL SELECT id,'total',total_id,total_accrued,0,total_charged,0 FROM totals WHERE has_total
), reconciled AS (
 INSERT INTO %[1]s (%[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT id,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM desired
 ON CONFLICT (%[2]s,window_kind,window_id) DO UPDATE SET
  accrued=GREATEST(%[1]s.accrued,EXCLUDED.accrued),
  unpriced_attempts=GREATEST(%[1]s.unpriced_attempts,EXCLUDED.unpriced_attempts),
  charged=GREATEST(%[1]s.charged,EXCLUDED.charged),
  uncharged_attempts=GREATEST(%[1]s.uncharged_attempts,EXCLUDED.uncharged_attempts)
 RETURNING %[2]s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
) SELECT r.%[2]s::text,(SELECT daily_id FROM budget_calendar),
 MAX(r.accrued) FILTER (WHERE r.window_kind='day')::text,MAX(r.charged) FILTER (WHERE r.window_kind='day')::text,(SELECT monthly_id FROM budget_calendar),
 MAX(r.accrued) FILTER (WHERE r.window_kind='month')::text,MAX(r.charged) FILTER (WHERE r.window_kind='month')::text,
 MAX(r.unpriced_attempts) FILTER (WHERE r.window_kind='month')::bigint,
 MAX(r.uncharged_attempts) FILTER (WHERE r.window_kind='month')::bigint,
 (SELECT weekly_id FROM budget_calendar),MAX(r.accrued) FILTER (WHERE r.window_kind='week')::text,MAX(r.charged) FILTER (WHERE r.window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar),(SELECT daily_end FROM budget_calendar),
 (SELECT monthly_start FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar),
 MAX(r.window_id) FILTER (WHERE r.window_kind='total')::bigint,
 MAX(r.accrued) FILTER (WHERE r.window_kind='total')::text,
 MAX(r.charged) FILTER (WHERE r.window_kind='total')::text,
 a.total_start, a.total_end, statement_timestamp()
FROM reconciled r JOIN accounts a ON a.id=r.%[2]s GROUP BY r.%[2]s, a.total_start, a.total_end ORDER BY r.%[2]s`, s.table, s.column, s.pruneScope(scoped), head)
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
  FROM olp.api_keys_with_limits k
  LEFT JOIN LATERAL olp.custom_budget_window(
    COALESCE(k.spend_reset_at, k.created_at),
    olp.parse_budget_duration_secs(k.effective_limits->>'budget_duration'),
    $1::timestamptz
  ) cw ON (k.effective_limits->>'total_cost_limit' IS NOT NULL)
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

var reconciliationSnapshotsSQL = reconcileCostWindowsWithTotalSQL(keyWindows, false, keyReconciliationHead(false))
var reconciliationKeySnapshotSQL = reconcileCostWindowsWithTotalSQL(keyWindows, true, keyReconciliationHead(true))

var reconciliationGroupSnapshotsSQL = reconcileCostWindowsSQL(groupWindows, false, `accounts AS (
 SELECT id FROM olp.budget_groups_with_limits
 WHERE $1::timestamptz IS NOT NULL
   AND (effective_limits->>'daily_cost_limit' IS NOT NULL OR effective_limits->>'monthly_cost_limit' IS NOT NULL OR effective_limits->>'weekly_cost_limit' IS NOT NULL)
), usage AS (
 SELECT fact.budget_group_id AS id,fact.observed_at,(COALESCE(fact.estimated_cost,0)+fact.cache_budget_cost)::numeric AS cost,
   (COALESCE(fact.charge,0)+fact.cache_budget_charge)::numeric AS charge,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN fact.charge_status<>'not_billable' AND fact.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) fact JOIN accounts a ON a.id = fact.budget_group_id
 WHERE fact.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
 UNION ALL
 SELECT hourly.budget_group_id AS id,hourly.budget_bucket,(COALESCE(hourly.estimated_cost,0)+hourly.cache_budget_cost)::numeric,(COALESCE(hourly.charge,0)+hourly.cache_budget_charge)::numeric,hourly.unpriced_attempt_count,hourly.uncharged_attempt_count
 FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly JOIN accounts a ON a.id = hourly.budget_group_id
 WHERE hourly.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='group' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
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

var aggregateSnapshotsSQL = reconcileCostWindowsWithTotalSQL(aggregateWindows, true, `accounts AS (
 SELECT a.id, a.installation_id, a.organization_id, a.project_id, a.attribution_key, a.attribution_value,
        a.api_key_id, a.route_slug, a.upstream_model,
        COALESCE(a.spend_reset_at, k.spend_reset_at) AS spend_reset_at,
        (cfg.lim->>'total_cost_limit' IS NOT NULL) AS has_total,
        cw.window_id AS total_id, cw.start_at AS total_start, cw.end_at AS total_end
 FROM olp.aggregate_budget_accounts a
 LEFT JOIN olp.api_keys k ON k.id = a.api_key_id
 CROSS JOIN LATERAL (
   SELECT CASE
     WHEN a.upstream_model IS NOT NULL THEN k.policy->'model_limits'->a.upstream_model
     WHEN a.route_slug IS NOT NULL THEN k.policy->'route_limits'->a.route_slug
     ELSE NULL
   END AS lim
 ) cfg
 LEFT JOIN LATERAL olp.custom_budget_window(
   COALESCE(a.spend_reset_at, k.spend_reset_at, a.created_at),
   olp.parse_budget_duration_secs(cfg.lim->>'budget_duration'),
   $1::timestamptz
 ) cw ON (cfg.lim->>'total_cost_limit' IS NOT NULL)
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

var endUserSnapshotsSQL = reconcileCostWindowsSQL(endUserWindows, true, `accounts AS (
 SELECT a.* FROM olp.end_user_accounts a
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), usage AS (
 SELECT a.id,f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) f ON f.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=f.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND f.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
 UNION ALL
 SELECT a.id,h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) h ON h.end_user_digest=a.end_user_digest
 JOIN olp.api_keys k ON k.id=h.api_key_id
 WHERE (a.api_key_id=k.id OR a.project_id=k.project_id)
   AND h.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND h.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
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
