CREATE INDEX code_paid_bindings_runner ON olp.code_paid_bindings (runner_id) WHERE runner_id IS NOT NULL;
CREATE INDEX code_accounts_runner ON olp.code_accounts (runner_id) WHERE runner_id IS NOT NULL;

CREATE OR REPLACE VIEW olp.code_plugin_authority AS
SELECT r.id,r.project_id,r.owner_id,r.placement,r.provider,r.settings_digest,r.profile_id,b.digest,r.identity_id,r.available_models,
    (r.revoked_at IS NULL AND b.revoked_at IS NULL AND u.active AND u.oidc_authorized
        AND (u.access_scope='global' OR m.user_id IS NOT NULL)) AS authorized,
    coalesce(r.signed_in AND r.online_until>now() AND r.session_id IS NOT NULL,false) AS ready,
    coalesce(r.online_until>now() AND r.session_id IS NOT NULL,false) AS online
FROM olp.code_plugin_runners r
JOIN olp.code_plugin_builds b ON b.id=r.build_id
JOIN olp.users u ON u.id=r.owner_id
LEFT JOIN olp.effective_project_members m ON m.project_id=r.project_id AND m.user_id=r.owner_id;
