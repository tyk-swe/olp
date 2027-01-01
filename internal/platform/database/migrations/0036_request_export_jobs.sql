-- Async request log export jobs with column selection, progress tracking,
-- cancellation, and TTL artifact expiration.

CREATE TABLE olp.request_export_jobs (
    id                    uuid        PRIMARY KEY,
    principal_key         text        NOT NULL,
    created_by_user_id    uuid,
    created_by_token_id   uuid,
    all_projects          boolean     NOT NULL DEFAULT false,
    project_ids           uuid[]      NOT NULL DEFAULT '{}',
    can_read_payloads     boolean     NOT NULL DEFAULT false,
    format                text        NOT NULL CHECK (format IN ('csv', 'jsonl')),
    jsonl_format          text        CHECK (jsonl_format IS NULL OR jsonl_format IN ('eval_record', 'openai_messages')),
    filters               jsonb       NOT NULL DEFAULT '{}'::jsonb,
    requested_fields      text[],
    effective_fields      text[]      NOT NULL DEFAULT '{}',
    status                text        NOT NULL CHECK (status IN ('queued', 'running', 'completed', 'failed', 'cancelled', 'expired')),
    row_count             bigint      NOT NULL DEFAULT 0 CHECK (row_count >= 0),
    max_rows              integer     NOT NULL DEFAULT 50000 CHECK (max_rows > 0 AND max_rows <= 50000),
    cancel_requested      boolean     NOT NULL DEFAULT false,
    artifact_storage      text        CHECK (artifact_storage IS NULL OR artifact_storage = 'postgres'),
    artifact_ref          text,
    artifact_content_type text,
    artifact_filename     text,
    artifact_bytes        bigint      CHECK (artifact_bytes IS NULL OR artifact_bytes >= 0),
    artifact_sha256       text,
    error_code            text,
    error_message         text,
    started_at            timestamptz,
    completed_at          timestamptz,
    expires_at            timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE olp.request_export_artifacts (
    ref              text        PRIMARY KEY,
    content_type     text        NOT NULL,
    filename         text        NOT NULL,
    content_length   bigint      NOT NULL CHECK (content_length >= 0),
    sha256           text        NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE olp.request_export_artifact_chunks (
    ref        text    NOT NULL REFERENCES olp.request_export_artifacts (ref) ON DELETE CASCADE,
    seq        integer NOT NULL CHECK (seq >= 0),
    data       bytea   NOT NULL,
    PRIMARY KEY (ref, seq)
);

CREATE INDEX request_export_jobs_queue_idx
    ON olp.request_export_jobs (created_at ASC)
    WHERE status = 'queued' AND NOT cancel_requested;

CREATE INDEX request_export_jobs_principal_created_idx
    ON olp.request_export_jobs (principal_key, created_at DESC, id DESC);

CREATE INDEX request_export_jobs_active_idx
    ON olp.request_export_jobs (status)
    WHERE status IN ('queued', 'running');

CREATE INDEX request_export_jobs_expires_idx
    ON olp.request_export_jobs (expires_at ASC)
    WHERE status = 'completed' AND expires_at IS NOT NULL;

ALTER TABLE olp.worker_task_health
    DROP CONSTRAINT worker_task_health_task_check,
    ADD CONSTRAINT worker_task_health_task_check CHECK (task = ANY (ARRAY[
        'request_metadata_consumer'::text,
        'maintenance'::text,
        'cost_reconciliation'::text,
        'request_metadata_gateway_epoch_detection'::text,
        'media_reconciliation'::text,
        'notification_delivery'::text,
        'grant_refresh'::text,
        'health_probes'::text,
        'export_delivery'::text,
        'managed_export_delivery'::text,
        'focus_export'::text,
        'billing_import'::text,
        'batch_settlement'::text,
        'execution_debits'::text,
        'retained_settlement'::text,
        'code_allowance_read'::text,
        'pricing_sync'::text,
        'key_rotation'::text,
        'request_export'::text
    ]));
