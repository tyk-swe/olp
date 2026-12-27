-- Weighted prompt labels (canary splits totaling 100 per publication + label)
-- and project-scoped evaluation datasets, items, runs, and per-item results.

ALTER TABLE olp.prompt_labels
    ADD COLUMN weight integer NOT NULL DEFAULT 100
        CONSTRAINT prompt_labels_weight_check CHECK (weight BETWEEN 1 AND 100);

ALTER TABLE olp.prompt_labels
    DROP CONSTRAINT prompt_labels_pkey;

ALTER TABLE olp.prompt_labels
    ADD CONSTRAINT prompt_labels_pkey PRIMARY KEY (publication_id, label, revision_id);

CREATE INDEX attempts_prompt_id_idx
    ON olp.attempts ((routing->'prompt'->>'id'))
    WHERE routing->'prompt' IS NOT NULL;

CREATE TABLE olp.eval_datasets (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    etag uuid NOT NULL,
    created_by uuid NOT NULL REFERENCES olp.users(id),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT eval_datasets_name_check CHECK (char_length(btrim(name)) BETWEEN 1 AND 100),
    CONSTRAINT eval_datasets_description_check CHECK (char_length(description) <= 2000)
);

CREATE UNIQUE INDEX eval_datasets_project_name_idx
    ON olp.eval_datasets (project_id, lower(name));

CREATE INDEX eval_datasets_project_idx
    ON olp.eval_datasets (project_id, id DESC);

CREATE TABLE olp.eval_dataset_items (
    id uuid PRIMARY KEY,
    dataset_id uuid NOT NULL REFERENCES olp.eval_datasets(id) ON DELETE CASCADE,
    input text NOT NULL DEFAULT '',
    variables jsonb NOT NULL DEFAULT '{}'::jsonb,
    expected_output text NOT NULL DEFAULT '',
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT eval_dataset_items_variables_check CHECK (jsonb_typeof(variables) = 'object' AND octet_length(variables::text) <= 65536),
    CONSTRAINT eval_dataset_items_metadata_check CHECK (jsonb_typeof(metadata) = 'object' AND octet_length(metadata::text) <= 16384),
    CONSTRAINT eval_dataset_items_input_check CHECK (octet_length(input) <= 65536),
    CONSTRAINT eval_dataset_items_expected_check CHECK (octet_length(expected_output) <= 65536)
);

CREATE INDEX eval_dataset_items_dataset_idx
    ON olp.eval_dataset_items (dataset_id, id DESC);

CREATE TABLE olp.eval_runs (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES olp.projects(id) ON DELETE CASCADE,
    dataset_id uuid NOT NULL REFERENCES olp.eval_datasets(id) ON DELETE CASCADE,
    prompt_id uuid NOT NULL REFERENCES olp.agent_publications(id) ON DELETE CASCADE,
    revision_id uuid NOT NULL REFERENCES olp.agent_publication_revisions(id),
    route_slug text NOT NULL,
    graders jsonb NOT NULL DEFAULT '[]'::jsonb,
    max_items integer NOT NULL DEFAULT 100,
    max_cost_usd numeric(18,8) NULL,
    status text NOT NULL DEFAULT 'queued',
    total_items integer NOT NULL DEFAULT 0,
    completed_items integer NOT NULL DEFAULT 0,
    passed_items integer NOT NULL DEFAULT 0,
    failed_items integer NOT NULL DEFAULT 0,
    error_items integer NOT NULL DEFAULT 0,
    estimated_cost_usd numeric(18,8) NOT NULL DEFAULT 0,
    mean_latency_ms double precision NULL,
    error_message text NOT NULL DEFAULT '',
    created_by uuid NOT NULL REFERENCES olp.users(id),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    started_at timestamp with time zone NULL,
    completed_at timestamp with time zone NULL,
    CONSTRAINT eval_runs_route_slug_check CHECK (char_length(btrim(route_slug)) BETWEEN 1 AND 128),
    CONSTRAINT eval_runs_graders_check CHECK (jsonb_typeof(graders) = 'array' AND octet_length(graders::text) <= 65536),
    CONSTRAINT eval_runs_max_items_check CHECK (max_items BETWEEN 1 AND 500),
    CONSTRAINT eval_runs_max_cost_check CHECK (max_cost_usd IS NULL OR max_cost_usd > 0),
    CONSTRAINT eval_runs_status_check CHECK (status IN ('queued', 'running', 'completed', 'failed', 'cancelled'))
);

CREATE INDEX eval_runs_project_idx
    ON olp.eval_runs (project_id, id DESC);

CREATE INDEX eval_runs_prompt_idx
    ON olp.eval_runs (prompt_id, id DESC);

CREATE TABLE olp.eval_run_results (
    id uuid PRIMARY KEY,
    run_id uuid NOT NULL REFERENCES olp.eval_runs(id) ON DELETE CASCADE,
    item_id uuid NOT NULL REFERENCES olp.eval_dataset_items(id) ON DELETE CASCADE,
    status text NOT NULL,
    output_text text NOT NULL DEFAULT '',
    expected_output text NOT NULL DEFAULT '',
    latency_ms integer NULL,
    estimated_cost_usd numeric(18,8) NULL,
    grader_results jsonb NOT NULL DEFAULT '[]'::jsonb,
    error_message text NOT NULL DEFAULT '',
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    CONSTRAINT eval_run_results_status_check CHECK (status IN ('passed', 'failed', 'error', 'skipped')),
    CONSTRAINT eval_run_results_grader_results_check CHECK (jsonb_typeof(grader_results) = 'array')
);

CREATE INDEX eval_run_results_run_idx
    ON olp.eval_run_results (run_id, id);
