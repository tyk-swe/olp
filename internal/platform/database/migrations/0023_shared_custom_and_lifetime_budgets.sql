ALTER TABLE olp.budget_group_cost_windows
  DROP CONSTRAINT budget_group_cost_windows_window_kind_check,
  ADD CONSTRAINT budget_group_cost_windows_window_kind_check CHECK ((window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text, 'total'::text])));

ALTER TABLE olp.end_user_cost_windows
  DROP CONSTRAINT end_user_cost_windows_window_kind_check,
  ADD CONSTRAINT end_user_cost_windows_window_kind_check CHECK ((window_kind = ANY (ARRAY['day'::text, 'week'::text, 'month'::text, 'total'::text])));

ALTER TABLE olp.budget_groups
  ADD COLUMN total_cost_limit numeric(24,12),
  ADD COLUMN budget_duration text,
  ADD COLUMN spend_reset_at timestamp with time zone,
  ADD COLUMN total_anchor_at timestamp with time zone,
  ADD CONSTRAINT budget_groups_total_cost_limit_check CHECK (((total_cost_limit IS NULL) OR (total_cost_limit > (0)::numeric))),
  ADD CONSTRAINT budget_groups_budget_duration_check CHECK (((budget_duration IS NULL) OR ((olp.parse_budget_duration_secs(budget_duration) IS NOT NULL) AND (total_cost_limit IS NOT NULL)))),
  DROP CONSTRAINT budget_group_policy_lifetime,
  ADD CONSTRAINT budget_group_policy_lifetime CHECK ((
    (
      (retired_at IS NULL)
      AND (created_by IS NOT NULL)
      AND (
        (limit_template IS NOT NULL)
        OR (daily_cost_limit IS NOT NULL)
        OR (weekly_cost_limit IS NOT NULL)
        OR (monthly_cost_limit IS NOT NULL)
        OR (total_cost_limit IS NOT NULL)
        OR (requests_per_minute IS NOT NULL)
        OR (tokens_per_minute IS NOT NULL)
        OR (max_concurrency IS NOT NULL)
      )
    )
    OR (
      (retired_at IS NOT NULL)
      AND (limit_template IS NULL)
      AND (daily_cost_limit IS NULL)
      AND (weekly_cost_limit IS NULL)
      AND (monthly_cost_limit IS NULL)
      AND (total_cost_limit IS NULL)
      AND (budget_duration IS NULL)
      AND (requests_per_minute IS NULL)
      AND (tokens_per_minute IS NULL)
      AND (max_concurrency IS NULL)
    )
  ));

ALTER TABLE olp.end_user_accounts
  ADD COLUMN created_at timestamp with time zone DEFAULT now() NOT NULL,
  ADD COLUMN spend_reset_at timestamp with time zone,
  ADD COLUMN total_anchor_at timestamp with time zone;

ALTER TABLE olp.aggregate_budget_accounts
  ADD COLUMN total_anchor_at timestamp with time zone;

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
    g.total_anchor_at
   FROM (olp.budget_groups g
     LEFT JOIN olp.projects p ON ((p.id = g.project_id)))
  WHERE (g.retired_at IS NULL);
