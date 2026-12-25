-- A key's route budget follows the published slug, including a wildcard suffix.
ALTER TABLE olp.aggregate_budget_accounts
  DROP CONSTRAINT aggregate_budget_accounts_route_slug_check,
  ADD CONSTRAINT aggregate_budget_accounts_route_slug_check CHECK (
    route_slug ~ '^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$'
    OR (
      route_slug ~ '^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,253}/[*]$'
      AND route_slug !~ '//|[.][.]|/[.]/'
    )
  );
