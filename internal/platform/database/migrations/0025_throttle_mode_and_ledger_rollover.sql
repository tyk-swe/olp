ALTER TABLE olp.budget_groups
  DROP CONSTRAINT budget_groups_enforcement_mode_check,
  ADD CONSTRAINT budget_groups_enforcement_mode_check CHECK ((enforcement_mode = ANY (ARRAY['hard'::text, 'soft'::text, 'throttle'::text]))),
  ADD COLUMN throttle_percent integer,
  ADD COLUMN throttle_requests_per_minute bigint,
  ADD COLUMN throttle_tokens_per_minute bigint,
  ADD COLUMN rollover_overspend boolean DEFAULT false NOT NULL,
  ADD COLUMN rollover_unused_cap numeric(24,12),
  ADD CONSTRAINT budget_groups_throttle_percent_check CHECK ((throttle_percent IS NULL) OR ((throttle_percent >= 1) AND (throttle_percent <= 99))),
  ADD CONSTRAINT budget_groups_throttle_requests_per_minute_check CHECK ((throttle_requests_per_minute IS NULL) OR ((throttle_requests_per_minute >= 1) AND (throttle_requests_per_minute <= 2147483647))),
  ADD CONSTRAINT budget_groups_throttle_tokens_per_minute_check CHECK ((throttle_tokens_per_minute IS NULL) OR ((throttle_tokens_per_minute >= 1) AND (throttle_tokens_per_minute <= '9007199254740991'::bigint))),
  ADD CONSTRAINT budget_groups_rollover_unused_cap_check CHECK ((rollover_unused_cap IS NULL) OR (rollover_unused_cap >= (0)::numeric));

CREATE OR REPLACE FUNCTION olp.effective_limits(local_limits jsonb, template_limits jsonb) RETURNS jsonb
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
 SELECT jsonb_build_object(
 'requests_per_minute',LEAST((local_limits->>'requests_per_minute')::bigint,(template_limits->>'requests_per_minute')::bigint),
 'tokens_per_minute',LEAST((local_limits->>'tokens_per_minute')::bigint,(template_limits->>'tokens_per_minute')::bigint),
 'max_concurrency',LEAST((local_limits->>'max_concurrency')::bigint,(template_limits->>'max_concurrency')::bigint),
 'daily_cost_limit',LEAST((local_limits->>'daily_cost_limit')::numeric,(template_limits->>'daily_cost_limit')::numeric)::text,
 'weekly_cost_limit',LEAST((local_limits->>'weekly_cost_limit')::numeric,(template_limits->>'weekly_cost_limit')::numeric)::text,
 'monthly_cost_limit',LEAST((local_limits->>'monthly_cost_limit')::numeric,(template_limits->>'monthly_cost_limit')::numeric)::text,
 'total_cost_limit',LEAST((local_limits->>'total_cost_limit')::numeric,(template_limits->>'total_cost_limit')::numeric)::text,
 'budget_duration',CASE
   WHEN local_limits->>'total_cost_limit' IS NULL THEN template_limits->>'budget_duration'
   WHEN template_limits->>'total_cost_limit' IS NULL THEN local_limits->>'budget_duration'
   WHEN local_limits->>'budget_duration' IS NULL OR template_limits->>'budget_duration' IS NULL THEN NULL
   WHEN olp.parse_budget_duration_secs(template_limits->>'budget_duration') > olp.parse_budget_duration_secs(local_limits->>'budget_duration')
    THEN template_limits->>'budget_duration'
   ELSE local_limits->>'budget_duration' END,
 'cost_basis',COALESCE(NULLIF(local_limits->>'cost_basis',''),NULLIF(template_limits->>'cost_basis',''),'cost'),
 'enforcement_mode',COALESCE(NULLIF(local_limits->>'enforcement_mode',''),NULLIF(template_limits->>'enforcement_mode',''),'hard'),
 'throttle_percent',CASE WHEN COALESCE(NULLIF(local_limits->>'enforcement_mode',''),template_limits->>'enforcement_mode')='throttle'
  THEN LEAST((local_limits->>'throttle_percent')::int,(template_limits->>'throttle_percent')::int) END,
 'throttle_requests_per_minute',CASE WHEN COALESCE(NULLIF(local_limits->>'enforcement_mode',''),template_limits->>'enforcement_mode')='throttle'
  THEN LEAST((local_limits->>'throttle_requests_per_minute')::bigint,(template_limits->>'throttle_requests_per_minute')::bigint) END,
 'throttle_tokens_per_minute',CASE WHEN COALESCE(NULLIF(local_limits->>'enforcement_mode',''),template_limits->>'enforcement_mode')='throttle'
  THEN LEAST((local_limits->>'throttle_tokens_per_minute')::bigint,(template_limits->>'throttle_tokens_per_minute')::bigint) END,
 'rollover_overspend',(COALESCE((local_limits->>'rollover_overspend')::boolean,false) OR COALESCE((template_limits->>'rollover_overspend')::boolean,false)),
 'rollover_unused_cap',LEAST((local_limits->>'rollover_unused_cap')::numeric,(template_limits->>'rollover_unused_cap')::numeric)::text);
$$;

-- Keep registry precedence identical for live deltas, reconciliation and
-- retention. An entry that only blocks a user does not replace their policy.
CREATE FUNCTION olp.end_user_limits(policy jsonb, digest text, templates jsonb, tier text, custom jsonb)
RETURNS jsonb LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT CASE
  WHEN tier IS NOT NULL OR jsonb_strip_nulls(custom) ?| ARRAY[
    'requests_per_minute','tokens_per_minute','max_concurrency',
    'daily_cost_limit','weekly_cost_limit','monthly_cost_limit','total_cost_limit'
  ] THEN olp.effective_limits(custom, templates->tier)
  ELSE olp.effective_limits(COALESCE(policy->'overrides'->digest, policy->'defaults'),
                            templates->(policy->>'limit_template'))
 END;
$$;

CREATE OR REPLACE VIEW olp.budget_groups_with_limits AS
 SELECT g.id,
    g.name,
    g.project_id,
    g.daily_cost_limit,
    g.monthly_cost_limit,
    g.etag,
    g.created_by,
    g.created_at,
    g.updated_at,
    g.limit_template,
    g.requests_per_minute,
    g.tokens_per_minute,
    g.max_concurrency,
    g.weekly_cost_limit,
    olp.effective_limits(to_jsonb(g.*), (p.limit_templates -> g.limit_template)) AS effective_limits,
    g.retired_at,
    g.cost_basis,
    g.enforcement_mode,
    g.total_cost_limit,
    g.budget_duration,
    g.spend_reset_at,
    g.total_anchor_at,
    g.throttle_percent,
    g.throttle_requests_per_minute,
    g.throttle_tokens_per_minute,
    g.rollover_overspend,
    g.rollover_unused_cap
   FROM (olp.budget_groups g
     LEFT JOIN olp.projects p ON ((p.id = g.project_id)))
  WHERE (g.retired_at IS NULL);

CREATE TABLE olp.budget_window_rollovers (
    owner_id uuid NOT NULL,
    window_kind text NOT NULL,
    window_id bigint NOT NULL,
    rollover_debt numeric(28,12) DEFAULT 0 NOT NULL,
    rollover_credit numeric(28,12) DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT budget_window_rollovers_pkey PRIMARY KEY (owner_id, window_kind, window_id),
    CONSTRAINT budget_window_rollovers_window_kind_check CHECK ((window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text, 'total'::text]))),
    CONSTRAINT budget_window_rollovers_window_id_check CHECK ((window_id >= 0)),
    CONSTRAINT budget_window_rollovers_debt_check CHECK ((rollover_debt >= (0)::numeric)),
    CONSTRAINT budget_window_rollovers_credit_check CHECK ((rollover_credit >= (0)::numeric))
);

CREATE FUNCTION olp.compute_window_rollover(
    base_cap numeric,
    prev_spend numeric,
    prev_debt numeric,
    prev_credit numeric,
    rollover_overspend boolean,
    rollover_unused_cap numeric
) RETURNS TABLE(rollover_debt numeric, rollover_credit numeric)
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE ROWS 1
    AS $$
DECLARE
  eff_cap numeric;
  eff_spend numeric;
BEGIN
  IF base_cap IS NULL OR base_cap <= 0 THEN
    rollover_debt := 0;
    rollover_credit := 0;
    RETURN NEXT;
    RETURN;
  END IF;
  eff_cap := base_cap + COALESCE(prev_credit, 0);
  eff_spend := COALESCE(prev_spend, 0) + COALESCE(prev_debt, 0);
  IF COALESCE(rollover_overspend, false) AND eff_spend > eff_cap THEN
    rollover_debt := eff_spend - eff_cap;
    rollover_credit := 0;
  ELSIF rollover_unused_cap IS NOT NULL AND eff_spend < eff_cap THEN
    rollover_debt := 0;
    rollover_credit := LEAST(eff_cap - eff_spend, rollover_unused_cap);
  ELSE
    rollover_debt := 0;
    rollover_credit := 0;
  END IF;
  RETURN NEXT;
END $$;

CREATE OR REPLACE FUNCTION olp.budget_allowances(owner uuid, effective jsonb, budget jsonb) RETURNS jsonb
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
  kind text;
  field text;
  cap numeric;
  extra numeric;
  expiry timestamptz;
  win bigint;
  r_debt numeric;
  r_credit numeric;
  eff_cap numeric;
  detail jsonb;
  exhausted boolean := false;
  mode text;
  pct int;
  state text;
  total_detail jsonb;
  total_cap numeric;
  total_eff numeric;
  duration_secs bigint;
  -- Aggregate reports read live usage. Key and group balances already
  -- include the ledger's opening debt in the materialized window.
  live_aggregate boolean;
BEGIN
 live_aggregate := EXISTS(SELECT 1 FROM olp.aggregate_budget_accounts WHERE id=owner);
 FOR kind,field IN SELECT * FROM (VALUES('day','daily'),('week','weekly'),('month','monthly')) v(k,f) LOOP
  cap:=(effective->>(field||'_cost_limit'))::numeric;
  SELECT window_id INTO win FROM olp.budget_window(kind,now());
  SELECT COALESCE(sum(amount),0),min(expires_at) INTO extra,expiry FROM olp.budget_increases
   WHERE owner_id=owner AND window_kind=kind AND window_id=win AND revoked_at IS NULL AND starts_at<=now() AND expires_at>now() AND cap IS NOT NULL;
  SELECT COALESCE(rw.rollover_debt,0),COALESCE(rw.rollover_credit,0) INTO r_debt,r_credit
   FROM olp.budget_window_rollovers rw
   WHERE rw.owner_id=owner AND rw.window_kind=kind AND rw.window_id=win;
  r_debt := COALESCE(r_debt, 0);
  r_credit := COALESCE(r_credit, 0);
  eff_cap := cap + extra + r_credit;
  detail:=COALESCE(budget->field,'{}'::jsonb)||jsonb_build_object(
   'effective_limit',eff_cap::text,
   'temporary_increase',extra::text,
   'increase_expires_at',expiry,
   'rollover_adjustment',(r_credit - r_debt)::text);
  IF live_aggregate AND r_debt > 0 THEN
   detail := detail || jsonb_build_object('accrued', ((detail->>'accrued')::numeric + r_debt)::text);
  END IF;
  IF detail ? 'remaining' THEN
   detail:=detail||jsonb_build_object('remaining',CASE WHEN cap IS NULL THEN NULL ELSE GREATEST(eff_cap-(detail->>'accrued')::numeric,0)::text END);
  END IF;
  IF cap IS NOT NULL AND (detail->>'accrued')::numeric >= eff_cap THEN
   exhausted := true;
  END IF;
  budget:=jsonb_set(budget,ARRAY[field],detail);
 END LOOP;

 IF budget ? 'total' AND jsonb_typeof(budget->'total') = 'object' THEN
  total_detail := budget->'total';
  total_cap := (effective->>'total_cost_limit')::numeric;
  duration_secs := olp.parse_budget_duration_secs(effective->>'budget_duration');
  r_debt := 0;
  r_credit := 0;
  IF duration_secs IS NOT NULL THEN
   win := floor(extract(epoch FROM (total_detail->>'window_ends_at')::timestamptz))::bigint - duration_secs;
   SELECT rw.rollover_debt,rw.rollover_credit INTO r_debt,r_credit
    FROM olp.budget_window_rollovers rw
    WHERE rw.owner_id=owner AND rw.window_kind='total' AND rw.window_id=win;
   r_debt := COALESCE(r_debt, 0);
   r_credit := COALESCE(r_credit, 0);
  END IF;
  total_eff := total_cap + r_credit;
  IF live_aggregate AND r_debt > 0 THEN
   total_detail := total_detail || jsonb_build_object('accrued', ((total_detail->>'accrued')::numeric + r_debt)::text);
  END IF;
  total_detail := total_detail || jsonb_build_object(
   'effective_limit',total_eff::text,'rollover_adjustment',(r_credit-r_debt)::text);
  IF total_detail ? 'remaining' THEN
   total_detail := total_detail || jsonb_build_object('remaining',GREATEST(total_eff-(total_detail->>'accrued')::numeric,0)::text);
  END IF;
  budget := jsonb_set(budget, ARRAY['total'], total_detail);
  IF total_eff IS NOT NULL AND (total_detail->>'accrued')::numeric >= total_eff THEN
   exhausted := true;
  END IF;
 END IF;

 mode := COALESCE(NULLIF(effective->>'enforcement_mode',''), 'hard');
 pct := (effective->>'throttle_percent')::int;
 IF NOT exhausted THEN
  state := 'normal';
 ELSIF mode = 'throttle' THEN
  state := 'throttled';
 ELSIF mode = 'soft' THEN
  state := 'soft_exceeded';
 ELSE
  state := 'exhausted';
 END IF;

 budget := budget || jsonb_build_object(
  'enforcement_mode', mode,
  'enforcement_state', state,
  'applied_throttle_percent', CASE WHEN state = 'throttled' THEN pct ELSE NULL END
 );
 RETURN budget;
END $$;
