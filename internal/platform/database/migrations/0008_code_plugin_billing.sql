ALTER TABLE olp.code_plugin_runners
    ADD COLUMN billing text NOT NULL DEFAULT 'included' CHECK (billing IN ('included','metered'));

ALTER TABLE olp.code_paid_bindings
    ADD COLUMN runner_id uuid REFERENCES olp.code_plugin_runners;

CREATE VIEW olp.code_plan_accounts AS
SELECT a.* FROM olp.code_published_accounts a
WHERE NOT EXISTS (SELECT 1 FROM olp.code_plugin_runners r WHERE r.id=a.account_id AND r.billing='metered');
