-- Organization-level guardrails enforced on admin API key writes across projects.
-- NULL means no organization key guardrails are configured.
ALTER TABLE olp.organizations
    ADD COLUMN key_guardrails_policy jsonb,
    ADD CONSTRAINT organizations_key_guardrails_policy_check
        CHECK (key_guardrails_policy IS NULL OR jsonb_typeof(key_guardrails_policy) = 'object');
