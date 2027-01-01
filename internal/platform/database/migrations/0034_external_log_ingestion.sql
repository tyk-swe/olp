-- Support external LLM log ingestion via POST /v1/logs:
-- 1. Allow 'external_log' in olp.requests (and attached partitions including olp.requests_default)
--    with a non-null api_key_id (enforced by existing requests_origin_key_check).
-- 2. Allow NULL provider_id on attempts, attempt_usage_facts, and attempt_usage_hourly
--    for unconfigured external providers while preserving the foreign key to olp.providers(id).
-- 3. Track caller-supplied idempotency keys / request IDs per project for race-free deduplication.

ALTER TABLE olp.requests
    DROP CONSTRAINT requests_origin_check;

ALTER TABLE olp.requests
    ADD CONSTRAINT requests_origin_check CHECK (
        origin = ANY (ARRAY[
            'caller'::text,
            'shadow'::text,
            'classifier'::text,
            'probe'::text,
            'playground'::text,
            'cache_embedding'::text,
            'batch_settlement'::text,
            'retained_settlement'::text,
            'external_log'::text
        ])
    );

ALTER TABLE olp.attempts
    ALTER COLUMN provider_id DROP NOT NULL;

ALTER TABLE olp.attempt_usage_facts
    ALTER COLUMN provider_id DROP NOT NULL;

ALTER TABLE olp.attempt_usage_hourly
    ALTER COLUMN provider_id DROP NOT NULL;

CREATE TABLE olp.external_log_idempotency (
    project_id uuid NOT NULL,
    idempotency_key text NOT NULL,
    request_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT external_log_idempotency_pkey PRIMARY KEY (project_id, idempotency_key),
    CONSTRAINT external_log_idempotency_project_fkey FOREIGN KEY (project_id)
        REFERENCES olp.projects (id) ON DELETE CASCADE,
    CONSTRAINT external_log_idempotency_key_check CHECK ((length(idempotency_key) >= 1) AND (length(idempotency_key) <= 256))
);

CREATE INDEX external_log_idempotency_created_at_idx
    ON olp.external_log_idempotency USING btree (created_at);
