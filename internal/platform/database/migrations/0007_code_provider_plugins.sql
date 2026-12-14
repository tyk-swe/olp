CREATE TABLE olp.code_plugin_builds (
    id uuid PRIMARY KEY,
    digest text NOT NULL UNIQUE CHECK (digest ~ '^[0-9a-f]{64}$'),
    manifest jsonb NOT NULL CHECK (jsonb_typeof(manifest) = 'object'),
    approved_by uuid NOT NULL REFERENCES olp.users,
    approved_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE TABLE olp.code_plugin_runners (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects,
    owner_id uuid NOT NULL REFERENCES olp.users,
    build_id uuid NOT NULL REFERENCES olp.code_plugin_builds,
    placement text NOT NULL CHECK (placement IN ('paired','managed')),
    name text NOT NULL,
    provider text NOT NULL,
    fingerprint text NOT NULL UNIQUE CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    settings_digest text NOT NULL CHECK (settings_digest ~ '^[0-9a-f]{64}$'),
    session_id uuid,
    online_until timestamptz,
    identity_id uuid,
    state_id uuid REFERENCES olp.secrets,
    generation bigint NOT NULL DEFAULT 0,
    discovery jsonb,
    discovered_at timestamptz,
    available_models jsonb CHECK (jsonb_typeof(available_models) = 'array'),
    profile_id text,
    signed_in boolean NOT NULL DEFAULT false,
    etag uuid NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    CHECK (state_id IS NULL OR (placement = 'managed' AND state_id=id)),
    CHECK (NOT signed_in OR identity_id IS NOT NULL)
);

CREATE INDEX code_plugin_runners_project ON olp.code_plugin_runners (project_id,owner_id);

ALTER TABLE olp.code_accounts
    ALTER COLUMN provider_id DROP NOT NULL,
    ALTER COLUMN credential_id DROP NOT NULL,
    ADD COLUMN runner_id uuid REFERENCES olp.code_plugin_runners,
    ADD CONSTRAINT code_account_source CHECK (
        (runner_id IS NULL AND provider_id IS NOT NULL AND credential_id IS NOT NULL)
        OR (runner_id IS NOT NULL AND runner_id=id AND provider_id IS NULL AND credential_id IS NULL)
    );

CREATE OR REPLACE FUNCTION olp.preserve_code_account() RETURNS trigger
    LANGUAGE plpgsql
    AS $$ BEGIN
    IF NEW.project_id <> OLD.project_id OR NEW.provider_id IS DISTINCT FROM OLD.provider_id
        OR NEW.runner_id IS DISTINCT FROM OLD.runner_id OR NEW.principal <> OLD.principal THEN
        RAISE EXCEPTION 'code account identity is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;

CREATE TABLE olp.code_plugin_shares (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects,
    runner_id uuid NOT NULL REFERENCES olp.code_plugin_runners,
    pool_id uuid NOT NULL REFERENCES olp.code_pools,
    models jsonb NOT NULL CHECK (jsonb_typeof(models) = 'array' AND jsonb_array_length(models)>0),
    offered_by uuid NOT NULL REFERENCES olp.users,
    offered_at timestamptz NOT NULL DEFAULT now(),
    approved_by uuid REFERENCES olp.users,
    approved_at timestamptz,
    revoked_at timestamptz,
    revoked_by uuid REFERENCES olp.users,
    CHECK ((approved_by IS NULL) = (approved_at IS NULL)),
    CHECK ((revoked_by IS NULL) = (revoked_at IS NULL))
);

CREATE UNIQUE INDEX code_plugin_active_share ON olp.code_plugin_shares (runner_id,pool_id) WHERE revoked_at IS NULL;

CREATE VIEW olp.code_plugin_authority AS
SELECT r.id,r.project_id,r.owner_id,r.placement,r.provider,r.settings_digest,r.profile_id,b.digest,r.identity_id,r.available_models,
    (r.revoked_at IS NULL AND b.revoked_at IS NULL AND u.active AND u.oidc_authorized
        AND (u.access_scope='global' OR m.user_id IS NOT NULL)) AS authorized,
    coalesce(r.signed_in AND r.online_until>now() AND r.session_id IS NOT NULL,false) AS ready
FROM olp.code_plugin_runners r
JOIN olp.code_plugin_builds b ON b.id=r.build_id
JOIN olp.users u ON u.id=r.owner_id
LEFT JOIN olp.effective_project_members m ON m.project_id=r.project_id AND m.user_id=r.owner_id;

CREATE VIEW olp.code_plugin_pool_access AS
SELECT p.id AS pool_id,a.id AS account_id,r.placement,r.profile_id,r.digest,r.provider,r.settings_digest,r.ready,
    coalesce((SELECT jsonb_agg(m.model ORDER BY m.ordinal)
        FROM jsonb_array_elements_text(a.models) WITH ORDINALITY m(model,ordinal)
        WHERE (r.available_models IS NULL OR r.available_models ? m.model)
            AND (r.placement='managed' OR p.kind='personal' OR s.models ? m.model)), '[]'::jsonb) AS models
FROM olp.code_plugin_authority r
JOIN olp.code_accounts a ON a.runner_id=r.id AND a.project_id=r.project_id AND a.principal=r.identity_id::text
JOIN olp.code_pool_accounts pa ON pa.account_id=a.id
JOIN olp.code_pools p ON p.id=pa.pool_id AND p.project_id=a.project_id
LEFT JOIN olp.code_plugin_shares s ON s.runner_id=r.id AND s.pool_id=p.id AND s.project_id=r.project_id
    AND s.offered_by=r.owner_id AND s.revoked_at IS NULL
LEFT JOIN olp.users reviewer ON reviewer.id=s.approved_by
LEFT JOIN olp.effective_project_members member ON member.project_id=p.project_id AND member.user_id=reviewer.id
WHERE r.authorized AND (
    r.placement='managed' OR (p.kind='personal' AND p.owner_user_id=r.owner_id)
    OR (p.kind='shared' AND reviewer.active AND reviewer.oidc_authorized AND reviewer.role IN ('owner','operator')
        AND (reviewer.access_scope='global' OR member.role='manager'))
);

CREATE VIEW olp.code_published_accounts AS
SELECT v.id AS revision_id, pa.pool_id, a.id AS account_id, a.provider_id, a.models, false AS paired
FROM olp.code_route_revisions v
JOIN olp.code_pool_accounts pa ON pa.pool_id=(v.document->>'pool_id')::uuid
JOIN olp.code_accounts a ON a.id=pa.account_id AND a.project_id=(v.document->>'project_id')::uuid
JOIN olp.providers p ON p.id=a.provider_id AND p.project_id=a.project_id AND p.state<>'disabled'
JOIN olp.provider_credentials c ON c.id=a.credential_id AND c.provider_id=p.id AND c.principal=a.principal
JOIN olp.provider_grants g ON g.credential_id=c.id
WHERE a.enabled AND c.revoked_at IS NULL AND g.lapsed_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>now())
    AND c.plugin_digest=v.connections->(p.id::text)->>'profile_revision'
    AND c.profile_id=v.connections->(p.id::text)->>'profile_id'
UNION ALL
SELECT v.id, x.pool_id, a.id, a.runner_id,
    coalesce((SELECT jsonb_agg(m.model ORDER BY m.ordinal)
        FROM jsonb_array_elements_text(x.models) WITH ORDINALITY m(model,ordinal)
        WHERE v.connections->(a.id::text)->'runner_models' ? m.model), '[]'::jsonb),
    x.placement='paired'
FROM olp.code_route_revisions v
JOIN olp.code_plugin_pool_access x ON x.pool_id=(v.document->>'pool_id')::uuid
JOIN olp.code_accounts a ON a.id=x.account_id AND a.project_id=(v.document->>'project_id')::uuid
WHERE a.enabled AND x.ready AND v.connections->(a.id::text)->>'kind'='code_plugin'
    AND v.connections->(a.id::text)->>'auth_mode'='runner'
    AND v.connections->(a.id::text)->>'profile_id'=x.profile_id
    AND v.connections->(a.id::text)->>'profile_revision'=x.digest
    AND v.connections->(a.id::text)->>'runner_settings'=x.settings_digest
    AND v.connections->(a.id::text)->>'runner_export'=x.provider;
