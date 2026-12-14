ALTER TABLE olp.aggregate_budget_accounts
    DROP CONSTRAINT aggregate_budget_accounts_route_slug_check,
    ADD CONSTRAINT aggregate_budget_accounts_route_slug_check CHECK (route_slug ~ '^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$'),
    DROP CONSTRAINT aggregate_budget_accounts_attribution_key_check,
    ADD CONSTRAINT aggregate_budget_accounts_attribution_key_check CHECK (attribution_key ~ '^[A-Za-z0-9_][A-Za-z0-9_.:/-]{0,63}$'),
    DROP CONSTRAINT aggregate_budget_accounts_attribution_value_check,
    ADD CONSTRAINT aggregate_budget_accounts_attribution_value_check CHECK (char_length(attribution_value) BETWEEN 1 AND 256 AND attribution_value !~ '[\x00-\x1f\x7f]');

ALTER TABLE olp.route_templates
    DROP CONSTRAINT route_templates_name_check,
    ADD CONSTRAINT route_templates_name_check CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$');

ALTER TABLE olp.attempt_usage_facts
    DROP CONSTRAINT attempt_usage_facts_selector_check,
    ADD CONSTRAINT attempt_usage_facts_selector_check CHECK (selector ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$'),
    DROP CONSTRAINT attempt_usage_facts_attribution_check,
    ADD CONSTRAINT attempt_usage_facts_attribution_check CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 8192);

ALTER TABLE olp.attempt_usage_hourly
    DROP CONSTRAINT attempt_usage_hourly_attribution_check,
    ADD CONSTRAINT attempt_usage_hourly_attribution_check CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 8192);

ALTER TABLE olp.requests
    DROP CONSTRAINT requests_attribution_check,
    ADD CONSTRAINT requests_attribution_check CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 8192);
