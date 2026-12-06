use olp_domain::attribution::DELEGATION_PAIR_KEY;

#[derive(Debug, Clone, Copy)]
pub(crate) struct Storage {
    pub table: &'static str,
    pub column: &'static str,
}

pub(crate) const KEY_WINDOWS: Storage = Storage {
    table: "olp.api_key_cost_windows",
    column: "api_key_id",
};
pub(crate) const GROUP_WINDOWS: Storage = Storage {
    table: "olp.budget_group_cost_windows",
    column: "budget_group_id",
};
pub(crate) const END_USER_WINDOWS: Storage = Storage {
    table: "olp.end_user_cost_windows",
    column: "account_id",
};
pub(crate) const AGGREGATE_WINDOWS: Storage = Storage {
    table: "olp.aggregate_cost_windows",
    column: "account_id",
};

pub(crate) fn cost_delta_sql(s: Storage) -> String {
    let table = s.table;
    let col = s.column;
    format!(
        "WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($6::timestamptz)),
 deltas (window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts) AS (
 VALUES ('day'::text,(SELECT daily_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint),
 ('month'::text,(SELECT monthly_id FROM budget_calendar),$2::text::numeric,$3::bigint,$4::text::numeric,$5::bigint),
 ('week'::text,(SELECT weekly_id FROM budget_calendar),$2::text::numeric,0::bigint,$4::text::numeric,0::bigint)
 ), applied AS (
 INSERT INTO {table} ({col},window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT $1::uuid,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM deltas
 ON CONFLICT ({col},window_kind,window_id) DO UPDATE SET
 accrued={table}.accrued+EXCLUDED.accrued,
 unpriced_attempts={table}.unpriced_attempts+EXCLUDED.unpriced_attempts,
 charged={table}.charged+EXCLUDED.charged,
 uncharged_attempts={table}.uncharged_attempts+EXCLUDED.uncharged_attempts
 RETURNING {col},window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
 ) SELECT {col}::text,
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
 FROM applied GROUP BY {col}"
    )
}

fn reconcile_cost_windows_sql(s: Storage, scoped: bool, head: &str) -> String {
    let table = s.table;
    let col = s.column;
    let prune = if scoped {
        format!("($2::uuid IS NULL OR {col}=$2::uuid) AND ")
    } else {
        String::new()
    };
    format!(
        "WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
{head}, totals AS (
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
 DELETE FROM {table}
 WHERE {prune}((window_kind='day' AND window_id<(SELECT daily_id FROM budget_calendar)) OR (window_kind='month' AND window_id<(SELECT monthly_id FROM budget_calendar)) OR (window_kind='week' AND window_id<(SELECT weekly_id FROM budget_calendar))) RETURNING 1
), desired AS (
 SELECT id,'day'::text AS window_kind,(SELECT daily_id FROM budget_calendar) AS window_id,daily_accrued AS accrued,0::bigint AS unpriced_attempts,daily_charged AS charged,0::bigint AS uncharged_attempts FROM totals
 UNION ALL
 SELECT id,'month',(SELECT monthly_id FROM budget_calendar),monthly_accrued,unpriced_attempts,monthly_charged,uncharged_attempts FROM totals
 UNION ALL SELECT id,'week',(SELECT weekly_id FROM budget_calendar),weekly_accrued,0,weekly_charged,0 FROM totals
), reconciled AS (
 INSERT INTO {table} ({col},window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)
 SELECT id,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts FROM desired
 ON CONFLICT ({col},window_kind,window_id) DO UPDATE SET
  accrued=GREATEST({table}.accrued,EXCLUDED.accrued),
  unpriced_attempts=GREATEST({table}.unpriced_attempts,EXCLUDED.unpriced_attempts),
  charged=GREATEST({table}.charged,EXCLUDED.charged),
  uncharged_attempts=GREATEST({table}.uncharged_attempts,EXCLUDED.uncharged_attempts)
 RETURNING {col},window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts
) SELECT {col}::text,(SELECT daily_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='day')::text,MAX(charged) FILTER (WHERE window_kind='day')::text,(SELECT monthly_id FROM budget_calendar),
 MAX(accrued) FILTER (WHERE window_kind='month')::text,MAX(charged) FILTER (WHERE window_kind='month')::text,
 MAX(unpriced_attempts) FILTER (WHERE window_kind='month')::bigint,
 MAX(uncharged_attempts) FILTER (WHERE window_kind='month')::bigint,
 (SELECT weekly_id FROM budget_calendar),MAX(accrued) FILTER (WHERE window_kind='week')::text,MAX(charged) FILTER (WHERE window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar),(SELECT daily_end FROM budget_calendar),
 (SELECT monthly_start FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),
 (SELECT weekly_start FROM budget_calendar),(SELECT weekly_end FROM budget_calendar)
FROM reconciled GROUP BY {col} ORDER BY {col}"
    )
}

pub(crate) fn reconciliation_snapshots_sql() -> String {
    reconcile_cost_windows_sql(
        KEY_WINDOWS,
        false,
        "accounts AS (
  SELECT id FROM olp.api_keys
  WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $1::timestamptz)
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
  WHERE fact.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND fact.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
  UNION ALL
  SELECT a.id, hourly.budget_bucket,
         (COALESCE(hourly.estimated_cost, 0)+hourly.cache_budget_cost)::numeric,
         (COALESCE(hourly.charge, 0)+hourly.cache_budget_charge)::numeric,
         hourly.unpriced_attempt_count, hourly.uncharged_attempt_count
  FROM (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) hourly
  JOIN accounts a ON a.id = hourly.api_key_id OR a.id = hourly.agent_principal_id
  WHERE hourly.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND hourly.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
  UNION ALL
  SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
  FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='key' AND o.owner_id=a.id)
  WHERE d.kind IN ('tool','agent') AND d.state='settled'
    AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
)",
    )
}

pub(crate) fn reconciliation_group_snapshots_sql() -> String {
    reconcile_cost_windows_sql(
        GROUP_WINDOWS,
        false,
        "accounts AS (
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
)",
    )
}

fn aggregate_ownership_sql(
    account: &str,
    project: &str,
    key: &str,
    route: &str,
    labels: &str,
) -> String {
    format!(
        "({account}.installation_id IS NOT NULL OR
 {account}.organization_id=(SELECT organization_id FROM olp.projects WHERE id={project}) OR
 ({account}.project_id={project} AND ({account}.attribution_key IS NULL OR {labels}->>{account}.attribution_key={account}.attribution_value)) OR
 ({account}.api_key_id={key} AND {account}.route_slug={route}))"
    )
}

fn budget_project_sql(key: &str, provider: &str, route: &str) -> String {
    format!(
        "COALESCE((SELECT project_id FROM olp.api_keys WHERE id={key}),(SELECT project_id FROM olp.providers WHERE id={provider}),(SELECT project_id FROM olp.routes WHERE slug={route}))"
    )
}

pub(crate) fn usage_project_sql(alias: &str) -> String {
    budget_project_sql(
        &format!("{alias}.api_key_id"),
        &format!("{alias}.provider_id"),
        &format!("{alias}.route_slug"),
    )
}

pub(crate) fn aggregate_fact_labels_sql(alias: &str) -> String {
    format!(
        "((COALESCE({alias}.attribution,'{{}}'::jsonb) - '{DELEGATION_PAIR_KEY}') || CASE WHEN NULLIF({alias}.delegation_pair_digest,'') IS NULL THEN '{{}}'::jsonb ELSE jsonb_build_object('{DELEGATION_PAIR_KEY}',{alias}.delegation_pair_digest) END)"
    )
}

pub(crate) fn aggregate_event_deltas_sql() -> String {
    let f_proj = usage_project_sql("f");
    let f_labels = aggregate_fact_labels_sql("f");
    let subj_proj = budget_project_sql("NULLIF($1,'')::uuid", "$2::uuid", "$3");
    let ownership =
        aggregate_ownership_sql("a", &f_proj, "f.api_key_id", "f.route_slug", &f_labels);
    format!(
        "WITH event_facts AS MATERIALIZED (
 SELECT * FROM olp.attempt_usage_facts WHERE event_id=$5::uuid AND ($6::uuid IS NULL OR attempt_id=$6::uuid) AND NOT budget_exempt
), subjects AS MATERIALIZED (
 SELECT {f_proj} AS project_id,f.api_key_id,f.route_slug,{f_labels} AS attribution FROM event_facts f
 UNION SELECT {subj_proj},NULLIF($1,'')::uuid,$3,$4::jsonb
), owners AS (
 SELECT id FROM olp.aggregate_budget_accounts WHERE installation_id IS NOT NULL
 UNION SELECT a.id FROM subjects s JOIN olp.projects p ON p.id=s.project_id
 JOIN olp.aggregate_budget_accounts a ON a.organization_id=p.organization_id
 UNION SELECT a.id FROM subjects s JOIN olp.aggregate_budget_accounts a ON a.project_id=s.project_id
 WHERE a.attribution_key IS NULL OR s.attribution->>a.attribution_key=a.attribution_value
 UNION SELECT a.id FROM subjects s JOIN olp.aggregate_budget_accounts a ON a.api_key_id=s.api_key_id AND a.route_slug=s.route_slug
) SELECT a.id::text,COALESCE(SUM(COALESCE(f.estimated_cost,0)+f.cache_budget_cost),0)::text,
 count(f.attempt_id) FILTER(WHERE f.charge_status<>'not_billable' AND f.unpriced),
 COALESCE(SUM(COALESCE(f.charge,0)+f.cache_budget_charge),0)::text,
 count(f.attempt_id) FILTER(WHERE f.charge_status<>'not_billable' AND f.charge IS NULL)
 FROM owners o JOIN olp.aggregate_budget_accounts a ON a.id=o.id LEFT JOIN event_facts f ON {ownership}
 GROUP BY a.id ORDER BY a.id"
    )
}

pub(crate) fn aggregate_snapshots_sql() -> String {
    let own_f = aggregate_ownership_sql(
        "a",
        "COALESCE(k.project_id,p.project_id,r.project_id)",
        "f.api_key_id",
        "f.route_slug",
        &aggregate_fact_labels_sql("f"),
    );
    let own_h = aggregate_ownership_sql(
        "a",
        "COALESCE(k.project_id,p.project_id,r.project_id)",
        "h.api_key_id",
        "h.route_slug",
        &aggregate_fact_labels_sql("h"),
    );
    let head = format!(
        "accounts AS (
 SELECT a.* FROM olp.aggregate_budget_accounts a
 WHERE $1::timestamptz IS NOT NULL AND ($2::uuid IS NULL OR a.id=$2::uuid)
), usage AS (
 SELECT a.id,f.observed_at,(COALESCE(f.estimated_cost,0)+f.cache_budget_cost)::numeric AS cost,
   (COALESCE(f.charge,0)+f.cache_budget_charge)::numeric AS charge,
   CASE WHEN f.charge_status<>'not_billable' AND f.unpriced THEN 1 ELSE 0 END::bigint AS unpriced_attempts,
   CASE WHEN f.charge_status<>'not_billable' AND f.charge IS NULL THEN 1 ELSE 0 END::bigint AS uncharged_attempts
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_facts WHERE NOT budget_exempt) f ON true
 LEFT JOIN olp.api_keys k ON k.id=f.api_key_id
 LEFT JOIN olp.providers p ON p.id=f.provider_id
 LEFT JOIN olp.routes r ON r.slug=f.route_slug
 WHERE {own_f}
   AND f.observed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND f.observed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
 UNION ALL
 SELECT a.id,h.budget_bucket,(COALESCE(h.estimated_cost,0)+h.cache_budget_cost)::numeric,(COALESCE(h.charge,0)+h.cache_budget_charge)::numeric,h.unpriced_attempt_count,h.uncharged_attempt_count
 FROM accounts a JOIN (SELECT * FROM olp.attempt_usage_hourly WHERE NOT budget_exempt) h ON true
 LEFT JOIN olp.api_keys k ON k.id=h.api_key_id
 LEFT JOIN olp.providers p ON p.id=h.provider_id
 LEFT JOIN olp.routes r ON r.slug=h.route_slug
 WHERE {own_h}
   AND h.budget_bucket >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND h.budget_bucket < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
 UNION ALL
 SELECT a.id,d.closed_at,d.observed_cost,d.observed_charge,0::bigint,0::bigint
 FROM olp.execution_debits d JOIN accounts a ON EXISTS(SELECT 1 FROM olp.execution_debit_owners o WHERE o.dispatch_id=d.id AND o.owner_kind='aggregate' AND o.owner_id=a.id)
 WHERE d.kind IN ('tool','agent') AND d.state='settled'
   AND d.closed_at >= LEAST((SELECT daily_start FROM budget_calendar),(SELECT monthly_start FROM budget_calendar),(SELECT weekly_start FROM budget_calendar)) AND d.closed_at < GREATEST((SELECT daily_end FROM budget_calendar),(SELECT monthly_end FROM budget_calendar),(SELECT weekly_end FROM budget_calendar))
)"
    );
    reconcile_cost_windows_sql(AGGREGATE_WINDOWS, true, &head)
}

pub(crate) fn end_user_snapshots_sql() -> String {
    reconcile_cost_windows_sql(
        END_USER_WINDOWS,
        true,
        "accounts AS (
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
)",
    )
}

pub(crate) const ADD_SUPPLY_COST_DELTA_SQL: &str = "WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($4::timestamptz)),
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
 MAX(accrued) FILTER(WHERE window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar), (SELECT daily_end FROM budget_calendar), (SELECT monthly_start FROM budget_calendar), (SELECT monthly_end FROM budget_calendar), (SELECT weekly_start FROM budget_calendar), (SELECT weekly_end FROM budget_calendar)
FROM applied GROUP BY owner_id";

pub(crate) const SUPPLY_SNAPSHOTS_SQL: &str = "WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),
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
 MAX(accrued) FILTER (WHERE window_kind='week')::text,
 (SELECT daily_start FROM budget_calendar), (SELECT daily_end FROM budget_calendar), (SELECT monthly_start FROM budget_calendar), (SELECT monthly_end FROM budget_calendar), (SELECT weekly_start FROM budget_calendar), (SELECT weekly_end FROM budget_calendar)
FROM current GROUP BY owner_id ORDER BY owner_id";
