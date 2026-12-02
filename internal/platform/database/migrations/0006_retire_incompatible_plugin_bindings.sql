DO $$
DECLARE
    blocked text;
BEGIN
    SELECT string_agg(DISTINCT quote_ident(g.name), ', ' ORDER BY quote_ident(g.name))
    INTO blocked
    FROM olp.guardrail_policy_revisions p
    CROSS JOIN LATERAL jsonb_array_elements(p.entries) e
    JOIN olp.guardrail_revisions v ON v.id = (e->>'revision_id')::uuid
    JOIN olp.guardrails g ON g.id = v.guardrail_id AND g.type = 'plugin'
    LEFT JOIN olp.plugins b ON b.digest = v.configuration->>'plugin_version' AND b.abi_version = 2
    WHERE b.digest IS NULL AND p.id IN (
        SELECT active_revision_id FROM olp.guardrail_policies WHERE retired_at IS NULL
        UNION SELECT policy_revision_id FROM olp.guardrail_attachments
        UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments
    );
    IF blocked IS NOT NULL THEN
        RAISE EXCEPTION 'Replace incompatible plugin guardrails in policies and attachments before upgrading: %', blocked;
    END IF;
END $$;

WITH incompatible_providers AS (
    SELECT DISTINCT p.id, p.created_by
    FROM olp.providers p
    JOIN olp.provider_revisions v ON v.provider_id = p.id
    LEFT JOIN olp.plugins b ON b.digest = v.configuration->>'profile_revision' AND b.abi_version = 2
    WHERE v.configuration->>'kind' = 'plugin' AND b.digest IS NULL
      AND (v.id = p.active_revision_id OR (p.state = 'draft' AND p.active_revision_id IS NULL))
), demoted_providers AS (
    UPDATE olp.providers p
    SET state = 'draft', active_revision = NULL, active_revision_id = NULL,
        draft_dirty = true, etag = uuidv7(), updated_at = now()
    FROM incompatible_providers bad
    WHERE p.id = bad.id AND p.active_revision_id IS NOT NULL
), retired_routes AS (
    UPDATE olp.routes r
    SET state = 'retired', retired_at = now(), retired_by = v.activated_by, etag = uuidv7()
    FROM olp.route_revisions v
    WHERE v.id = r.latest_revision_id AND r.state = 'active' AND (
        EXISTS (
            SELECT 1 FROM jsonb_array_elements(v.targets) target
            JOIN incompatible_providers bad ON bad.id::text = target->>'provider_id'
        ) OR EXISTS (
            SELECT 1 FROM jsonb_array_elements(v.behavior->'selectors') selector
            WHERE selector #>> '{when,plugin,digest}' IS NOT NULL
              AND NOT EXISTS (
                  SELECT 1 FROM olp.plugins b
                  WHERE b.digest = selector #>> '{when,plugin,digest}' AND b.abi_version = 2
              )
        )
    )
    RETURNING r.retired_by
), unpublished_code_routes AS (
    UPDATE olp.code_routes r
    SET latest_revision_id = NULL, etag = uuidv7()
    FROM olp.code_route_revisions v
    WHERE v.id = r.latest_revision_id AND EXISTS (
        SELECT 1
        FROM (SELECT value FROM jsonb_each(v.connections)
              UNION ALL SELECT value FROM jsonb_each(v.paid_connections)) connections
        WHERE value->>'kind' = 'plugin' AND NOT EXISTS (
            SELECT 1 FROM olp.plugins b WHERE b.digest = value->>'profile_revision' AND b.abi_version = 2
        )
    )
    RETURNING v.created_by
), deactivated_policies AS (
    UPDATE olp.guardrail_policies p
    SET active_revision_id = NULL, etag = uuidv7()
    FROM olp.guardrail_policy_revisions v
    WHERE p.active_revision_id = v.id AND p.retired_at IS NOT NULL AND EXISTS (
        SELECT 1 FROM jsonb_array_elements(v.entries) e
        JOIN olp.guardrail_revisions r ON r.id = (e->>'revision_id')::uuid
        JOIN olp.guardrails g ON g.id = r.guardrail_id AND g.type = 'plugin'
        WHERE NOT EXISTS (
            SELECT 1 FROM olp.plugins b WHERE b.digest = r.configuration->>'plugin_version' AND b.abi_version = 2
        )
    )
    RETURNING v.created_by
), deactivated_guardrails AS (
    UPDATE olp.guardrails g
    SET active_revision_id = NULL, etag = uuidv7()
    FROM olp.guardrail_revisions v
    WHERE g.active_revision_id = v.id AND g.type = 'plugin' AND NOT EXISTS (
        SELECT 1 FROM olp.plugins b WHERE b.digest = v.configuration->>'plugin_version' AND b.abi_version = 2
    )
    RETURNING v.created_by
), retired_grants AS (
    UPDATE olp.provider_grants g
    SET lapsed_at = now(), refresh_token_id = NULL, refresh_at = NULL,
        refresh_attempt_id = NULL, updated_at = now()
    FROM olp.provider_credentials c
    JOIN olp.providers p ON p.id = c.provider_id
    WHERE c.id = g.credential_id AND c.revoked_at IS NULL AND g.lapsed_at IS NULL
      AND c.plugin_digest IS NOT NULL AND NOT EXISTS (
          SELECT 1 FROM olp.plugins b WHERE b.digest = c.plugin_digest AND b.abi_version = 2
      )
    RETURNING old.refresh_token_id, p.created_by
), deleted_refresh_tokens AS (
    DELETE FROM olp.secrets s USING retired_grants g
    WHERE s.id = g.refresh_token_id AND s.purpose = 'provider_grant_refresh'
), actors AS (
    SELECT created_by FROM incompatible_providers
    UNION SELECT retired_by FROM retired_routes
    UNION SELECT created_by FROM unpublished_code_routes
    UNION SELECT created_by FROM deactivated_policies
    UNION SELECT created_by FROM deactivated_guardrails
    UNION SELECT created_by FROM retired_grants
)
SELECT set_config('olp.plugin_upgrade_publish_actor', created_by::text, true)
FROM actors ORDER BY created_by LIMIT 1;

UPDATE olp.plugins
SET approved_at = NULL, approved_by = NULL, etag = uuidv7()
WHERE abi_version <> 2 AND approved_at IS NOT NULL;
