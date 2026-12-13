ALTER TABLE olp.aggregate_budget_accounts
    DROP CONSTRAINT aggregate_budget_accounts_route_slug_check,
    ADD CONSTRAINT aggregate_budget_accounts_route_slug_check CHECK ((route_slug ~ '^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$'::text));
