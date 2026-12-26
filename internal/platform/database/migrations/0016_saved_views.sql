-- Saved views for Usage Reports and Request History, persisted per user,
-- project, or installation with strict visibility/project_id coupling.
CREATE TABLE olp.saved_views (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    scope text NOT NULL,
    visibility text NOT NULL,
    project_id uuid NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    owner_user_id uuid NOT NULL REFERENCES olp.users(id) ON DELETE CASCADE,
    filters jsonb NOT NULL DEFAULT '{}'::jsonb,
    etag uuid NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT saved_views_name_check CHECK (char_length(btrim(name)) BETWEEN 1 AND 60),
    CONSTRAINT saved_views_scope_check CHECK (scope IN ('usage', 'history')),
    CONSTRAINT saved_views_visibility_check CHECK (visibility IN ('personal', 'project', 'installation')),
    CONSTRAINT saved_views_visibility_project_check CHECK (
        (visibility = 'project' AND project_id IS NOT NULL)
        OR (visibility IN ('personal', 'installation') AND project_id IS NULL)
    ),
    CONSTRAINT saved_views_filters_object_check CHECK (jsonb_typeof(filters) = 'object')
);

CREATE UNIQUE INDEX saved_views_personal_name_idx
    ON olp.saved_views (owner_user_id, scope, lower(name))
    WHERE visibility = 'personal';

CREATE UNIQUE INDEX saved_views_project_name_idx
    ON olp.saved_views (project_id, scope, lower(name))
    WHERE visibility = 'project';

CREATE UNIQUE INDEX saved_views_installation_name_idx
    ON olp.saved_views (scope, lower(name))
    WHERE visibility = 'installation';

CREATE INDEX saved_views_scope_visibility_idx
    ON olp.saved_views (scope, visibility, project_id, owner_user_id);
