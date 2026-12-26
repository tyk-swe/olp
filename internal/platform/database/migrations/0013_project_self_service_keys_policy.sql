-- Project-level guardrails for personal self-service API keys.
-- NULL means self-service personal API keys are disabled for the project.
ALTER TABLE olp.projects
    ADD COLUMN self_service_keys_policy jsonb,
    ADD CONSTRAINT projects_self_service_keys_policy_check
        CHECK (self_service_keys_policy IS NULL OR jsonb_typeof(self_service_keys_policy) = 'object');

-- Creating an ordinary key as a manager must not grant self-service control
-- of that key after the manager loses project write access.
ALTER TABLE olp.api_keys
    ADD COLUMN personal boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT api_keys_personal_project_check
        CHECK (NOT personal OR (project_id IS NOT NULL AND workload_issuer_id IS NULL));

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
    k.spend_reset_at,
    k.personal
   FROM (olp.api_keys k
     LEFT JOIN olp.projects p ON ((p.id = k.project_id)));
