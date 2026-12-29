-- Project-scoped end-user registry with named budget tiers (limit templates),
-- optional custom admission limit overrides, and proactive blocking by digest.
-- Raw end-user identifiers are never persisted; only installation- and
-- project-scoped HMAC-SHA256 digests are stored.
CREATE TABLE olp.project_end_users (
    project_id uuid NOT NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    end_user_digest text NOT NULL,
    limit_template text NULL,
    limits jsonb NOT NULL DEFAULT '{}'::jsonb,
    blocked boolean NOT NULL DEFAULT false,
    etag uuid NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, end_user_digest),
    CONSTRAINT project_end_users_digest_check CHECK (end_user_digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT project_end_users_limits_object_check CHECK (jsonb_typeof(limits) = 'object')
);

CREATE INDEX project_end_users_limit_template_idx
    ON olp.project_end_users (project_id, limit_template)
    WHERE limit_template IS NOT NULL;

CREATE INDEX project_end_users_blocked_idx
    ON olp.project_end_users (project_id, blocked)
    WHERE blocked;
