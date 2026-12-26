-- Project-level guardrails for personal self-service API keys.
-- NULL means self-service personal API keys are disabled for the project.
ALTER TABLE olp.projects
    ADD COLUMN self_service_keys_policy jsonb,
    ADD CONSTRAINT projects_self_service_keys_policy_check
        CHECK (self_service_keys_policy IS NULL OR jsonb_typeof(self_service_keys_policy) = 'object');
