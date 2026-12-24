ALTER TABLE olp.budget_groups
  ADD COLUMN enforcement_mode text DEFAULT 'hard'::text NOT NULL,
  ADD CONSTRAINT budget_groups_enforcement_mode_check CHECK ((enforcement_mode = ANY (ARRAY['hard'::text, 'soft'::text])));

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
 'cost_basis',COALESCE(local_limits->>'cost_basis',template_limits->>'cost_basis','cost'),
 'enforcement_mode',COALESCE(local_limits->>'enforcement_mode',template_limits->>'enforcement_mode','hard'));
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
    g.enforcement_mode
   FROM (olp.budget_groups g
     LEFT JOIN olp.projects p ON ((p.id = g.project_id)))
  WHERE (g.retired_at IS NULL);

ALTER TABLE olp.notification_rules
  DROP CONSTRAINT notification_rules_subject_kind_check,
  ADD CONSTRAINT notification_rules_subject_kind_check CHECK ((subject_kind = ANY (ARRAY['api_key'::text, 'budget_group'::text, 'installation'::text, 'organization'::text, 'project'::text])));

ALTER TABLE olp.notification_deliveries
  DROP CONSTRAINT notification_budget_subject_check,
  ADD CONSTRAINT notification_budget_subject_check CHECK ((((window_id IS NULL) AND (num_nonnulls(budget_subject_kind, budget_subject_id, budget_window_kind) = 0)) OR ((window_id IS NOT NULL) AND (num_nonnulls(budget_subject_kind, budget_subject_id, budget_window_kind) = 3) AND (budget_subject_kind = ANY (ARRAY['api_key'::text, 'budget_group'::text, 'installation'::text, 'organization'::text, 'project'::text])) AND (budget_window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text])))));
