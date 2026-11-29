UPDATE olp.providers p
SET state = 'draft',
    active_revision = NULL,
    active_revision_id = NULL,
    draft_dirty = true,
    updated_at = now()
FROM olp.provider_revisions r
JOIN olp.plugins pl
  ON r.configuration->>'kind' = 'plugin'
 AND pl.digest = r.configuration->>'profile_revision'
WHERE p.active_revision_id = r.id
  AND pl.executable IS NOT NULL;

DELETE FROM olp.plugins WHERE executable IS NOT NULL;

ALTER TABLE olp.plugins
    DROP CONSTRAINT plugins_tier_check,
    DROP CONSTRAINT plugins_executable_check,
    DROP COLUMN executable,
    ALTER COLUMN module SET NOT NULL;

DELETE FROM olp.recent_auth WHERE purpose = 'plugin_permit';

ALTER TABLE olp.recent_auth
    DROP CONSTRAINT recent_auth_purpose_check,
    ADD CONSTRAINT recent_auth_purpose_check CHECK (
        purpose = ANY (ARRAY[
            'password_enrollment'::text,
            'oidc_link'::text,
            'oidc_unlink'::text,
            'saml_link'::text,
            'saml_unlink'::text,
            'mcp_executable_permit'::text,
            'mfa_manage'::text,
            'agent_delegation'::text
        ])
    );
