ALTER TABLE olp.api_keys
  ADD COLUMN spend_reset_at timestamp with time zone;

ALTER TABLE olp.aggregate_budget_accounts
  ADD COLUMN upstream_model text,
  ADD COLUMN spend_reset_at timestamp with time zone,
  ADD COLUMN created_at timestamp with time zone DEFAULT now() NOT NULL,
  ADD CONSTRAINT aggregate_budget_accounts_upstream_model_check CHECK ((upstream_model ~ '^[A-Za-z0-9][A-Za-z0-9._:@/+=-]{0,255}$'::text)),
  DROP CONSTRAINT aggregate_budget_owner,
  ADD CONSTRAINT aggregate_budget_owner CHECK ((
    (num_nonnulls(installation_id, organization_id, project_id, api_key_id) = 1)
    AND (
      (api_key_id IS NULL AND route_slug IS NULL AND upstream_model IS NULL)
      OR (api_key_id IS NOT NULL AND num_nonnulls(route_slug, upstream_model) = 1)
    )
  ));

CREATE UNIQUE INDEX aggregate_key_model_budget
  ON olp.aggregate_budget_accounts USING btree (api_key_id, upstream_model)
  WHERE (upstream_model IS NOT NULL);

ALTER TABLE olp.api_key_cost_windows
  DROP CONSTRAINT api_key_cost_windows_window_kind_check,
  ADD CONSTRAINT api_key_cost_windows_window_kind_check CHECK ((window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text, 'total'::text])));

ALTER TABLE olp.aggregate_cost_windows
  DROP CONSTRAINT aggregate_cost_windows_window_kind_check,
  ADD CONSTRAINT aggregate_cost_windows_window_kind_check CHECK ((window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text, 'total'::text])));

CREATE FUNCTION olp.parse_budget_duration_secs(raw text) RETURNS bigint
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE
    AS $$
DECLARE
  parts text[];
  qty bigint;
  unit text;
  secs bigint;
BEGIN
  IF raw IS NULL OR raw = '' THEN
    RETURN NULL;
  END IF;
  parts := regexp_match(raw, '^([1-9][0-9]*)(m|h|d|w)$');
  IF parts IS NULL THEN
    RETURN NULL;
  END IF;
  qty := parts[1]::bigint;
  unit := parts[2];
  secs := CASE unit
    WHEN 'm' THEN qty * 60
    WHEN 'h' THEN qty * 3600
    WHEN 'd' THEN qty * 86400
    WHEN 'w' THEN qty * 604800
    ELSE NULL
  END;
  IF secs IS NULL OR secs < 60 OR secs > 3650 * 86400 THEN
    RETURN NULL;
  END IF;
  RETURN secs;
END $$;

CREATE FUNCTION olp.custom_budget_window(anchor timestamp with time zone, duration_secs bigint, instant timestamp with time zone)
    RETURNS TABLE(window_id bigint, start_at timestamp with time zone, end_at timestamp with time zone)
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE ROWS 1
    AS $$
DECLARE
  eff_anchor timestamptz := COALESCE(anchor, instant);
  elapsed bigint;
  periods bigint;
BEGIN
  IF duration_secs IS NULL OR duration_secs <= 0 THEN
    start_at := eff_anchor;
    end_at := '2100-01-01T00:00:00Z'::timestamptz;
    window_id := GREATEST(0, floor(extract(epoch FROM start_at))::bigint);
    RETURN NEXT;
    RETURN;
  END IF;
  elapsed := GREATEST(0, floor(extract(epoch FROM (instant - eff_anchor)))::bigint);
  periods := elapsed / duration_secs;
  start_at := eff_anchor + make_interval(secs => (periods * duration_secs)::double precision);
  end_at := start_at + make_interval(secs => duration_secs::double precision);
  window_id := GREATEST(0, floor(extract(epoch FROM start_at))::bigint);
  RETURN NEXT;
END $$;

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
 'budget_duration',COALESCE(local_limits->>'budget_duration',template_limits->>'budget_duration'),
 'cost_basis',COALESCE(local_limits->>'cost_basis',template_limits->>'cost_basis','cost'),
 'enforcement_mode',COALESCE(local_limits->>'enforcement_mode',template_limits->>'enforcement_mode','hard'));
$$;

CREATE OR REPLACE VIEW olp.api_keys_with_limits AS
 SELECT k.id,
    k.lookup_id,
    k.digest,
    k.name,
    k.created_by,
    k.policy,
    k.etag,
    k.expires_at,
    k.revoked_at,
    k.rotated_at,
    k.created_at,
    k.project_id,
    k.budget_group_id,
    k.limit_lookup_id,
    k.workload_issuer_id,
    k.workload_digest,
    k.workload_mapping,
    k.paused_at,
    k.paused_authority_sequence,
    olp.effective_limits(k.policy, (p.limit_templates -> (k.policy ->> 'limit_template'::text))) AS effective_limits,
    k.spend_reset_at
   FROM (olp.api_keys k
     LEFT JOIN olp.projects p ON ((p.id = k.project_id)));
