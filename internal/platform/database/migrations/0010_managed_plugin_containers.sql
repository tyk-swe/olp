CREATE TABLE olp.code_plugin_bundles (
    digest text PRIMARY KEY CHECK (digest = encode(sha256(archive),'hex')),
    size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 1 AND 67108864),
    archive bytea NOT NULL CHECK (octet_length(archive) = size_bytes),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE olp.code_plugin_stage_jobs (
    id uuid PRIMARY KEY,
    created_by uuid NOT NULL REFERENCES olp.users,
    source text NOT NULL,
    include_pi boolean NOT NULL DEFAULT false,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','staging','ready','approved','failed','expired')),
    token_hash text NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    container_ref text,
    manifest jsonb CHECK (jsonb_typeof(manifest) = 'object'),
    suggested_origins jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(suggested_origins) = 'array'),
    bundle_digest text REFERENCES olp.code_plugin_bundles,
    error_detail text,
    logs text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

ALTER TABLE olp.code_plugin_builds
    ADD COLUMN bundle_digest text REFERENCES olp.code_plugin_bundles,
    ADD COLUMN egress_mode text NOT NULL DEFAULT 'allowlist' CHECK (egress_mode IN ('allowlist','public_https')),
    ADD COLUMN allowed_origins jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(allowed_origins) = 'array'),
    ADD COLUMN etag uuid NOT NULL DEFAULT gen_random_uuid();

UPDATE olp.code_plugin_builds SET allowed_origins = manifest->'permissions'->'origins'
WHERE jsonb_typeof(manifest->'permissions'->'origins') = 'array';

ALTER TABLE olp.code_plugin_runners
    ADD COLUMN execution_mode text NOT NULL DEFAULT 'external' CHECK (execution_mode IN ('external','container')),
    ADD COLUMN desired_state text NOT NULL DEFAULT 'running' CHECK (desired_state IN ('running','sleeping','stopped')),
    ADD COLUMN runtime_state text NOT NULL DEFAULT 'offline' CHECK (runtime_state IN ('offline','starting','running','sleeping','stopped','error')),
    ADD COLUMN container_ref text,
    ADD COLUMN last_active_at timestamptz,
    ADD COLUMN last_error text,
    ADD COLUMN options jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(options) = 'object');

CREATE TABLE olp.code_plugin_connect_tokens (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects,
    owner_id uuid NOT NULL REFERENCES olp.users,
    build_id uuid NOT NULL REFERENCES olp.code_plugin_builds,
    provider text NOT NULL,
    name text NOT NULL,
    token_hash text NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    consumed_at timestamptz,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE VIEW olp.code_plugin_authority AS
SELECT r.id,r.project_id,r.owner_id,r.placement,r.provider,r.settings_digest,r.profile_id,b.digest,r.identity_id,r.available_models,
    (r.revoked_at IS NULL AND b.revoked_at IS NULL AND u.active AND u.oidc_authorized
        AND (u.access_scope='global' OR m.user_id IS NOT NULL)) AS authorized,
    r.signed_in AND r.desired_state <> 'stopped' AND (
        coalesce(r.online_until>now() AND r.session_id IS NOT NULL,false)
        OR (r.placement='managed' AND r.execution_mode='container' AND r.state_id IS NOT NULL
            AND r.runtime_state IN ('sleeping','starting'))
    ) AS ready,
    coalesce(r.online_until>now() AND r.session_id IS NOT NULL,false) AS online,
    r.execution_mode,r.runtime_state,r.desired_state
FROM olp.code_plugin_runners r
JOIN olp.code_plugin_builds b ON b.id=r.build_id
JOIN olp.users u ON u.id=r.owner_id
LEFT JOIN olp.effective_project_members m ON m.project_id=r.project_id AND m.user_id=r.owner_id;
