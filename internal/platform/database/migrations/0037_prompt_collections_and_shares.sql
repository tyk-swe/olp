-- Prompt collections (nested up to 3 levels per project), read-only prompt shares
-- across projects or organizations, and fork provenance on prompt publications.

CREATE TABLE olp.prompt_collections (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    parent_id uuid NULL REFERENCES olp.prompt_collections(id) ON DELETE SET NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    etag uuid NOT NULL,
    created_by uuid NOT NULL REFERENCES olp.users(id),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT prompt_collections_name_check CHECK (char_length(btrim(name)) BETWEEN 1 AND 100 AND name !~ '[\x00\r\n]'),
    CONSTRAINT prompt_collections_description_check CHECK (char_length(description) <= 500),
    CONSTRAINT prompt_collections_no_self_parent_check CHECK (parent_id IS NULL OR parent_id <> id)
);

CREATE UNIQUE INDEX prompt_collections_project_parent_name_idx
    ON olp.prompt_collections (project_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name));

CREATE INDEX prompt_collections_project_idx
    ON olp.prompt_collections (project_id, id DESC);

CREATE INDEX prompt_collections_parent_idx
    ON olp.prompt_collections (parent_id)
    WHERE parent_id IS NOT NULL;

ALTER TABLE olp.agent_publications
    ADD COLUMN collection_id uuid NULL REFERENCES olp.prompt_collections(id) ON DELETE SET NULL,
    ADD COLUMN source_publication_id uuid NULL REFERENCES olp.agent_publications(id) ON DELETE SET NULL,
    ADD COLUMN source_revision_id uuid NULL REFERENCES olp.agent_publication_revisions(id) ON DELETE SET NULL,
    ADD CONSTRAINT agent_publications_prompt_collection_check CHECK (collection_id IS NULL OR kind = 'prompt'),
    ADD CONSTRAINT agent_publications_prompt_source_check CHECK ((source_publication_id IS NULL AND source_revision_id IS NULL) OR kind = 'prompt');

CREATE INDEX agent_publications_collection_idx
    ON olp.agent_publications (collection_id, id DESC)
    WHERE collection_id IS NOT NULL;

CREATE TABLE olp.prompt_shares (
    id uuid PRIMARY KEY,
    publication_id uuid NOT NULL REFERENCES olp.agent_publications(id) ON DELETE CASCADE,
    target_project_id uuid NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    target_organization_id uuid NULL REFERENCES olp.organizations(id) ON DELETE CASCADE,
    created_by uuid NOT NULL REFERENCES olp.users(id),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT prompt_shares_target_check CHECK (num_nonnulls(target_project_id, target_organization_id) = 1)
);

CREATE UNIQUE INDEX prompt_shares_pub_project_idx
    ON olp.prompt_shares (publication_id, target_project_id)
    WHERE target_project_id IS NOT NULL;

CREATE UNIQUE INDEX prompt_shares_pub_org_idx
    ON olp.prompt_shares (publication_id, target_organization_id)
    WHERE target_organization_id IS NOT NULL;

CREATE INDEX prompt_shares_target_project_idx
    ON olp.prompt_shares (target_project_id, publication_id)
    WHERE target_project_id IS NOT NULL;

CREATE INDEX prompt_shares_target_org_idx
    ON olp.prompt_shares (target_organization_id, publication_id)
    WHERE target_organization_id IS NOT NULL;

CREATE INDEX prompt_shares_publication_idx
    ON olp.prompt_shares (publication_id, id DESC);

CREATE FUNCTION olp.enforce_prompt_share_kind() RETURNS trigger
    LANGUAGE plpgsql
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM olp.agent_publications
        WHERE id = NEW.publication_id AND kind = 'prompt'
    ) THEN
        RAISE EXCEPTION 'only prompt publications can be shared'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER prompt_shares_enforce_prompt_kind
    BEFORE INSERT OR UPDATE ON olp.prompt_shares
    FOR EACH ROW
    EXECUTE FUNCTION olp.enforce_prompt_share_kind();
