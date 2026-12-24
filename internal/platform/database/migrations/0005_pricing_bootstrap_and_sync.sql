-- Allow system-attributed pricing sources and revisions (e.g. automatic startup
-- catalog bootstrap and scheduled pricing sync) without a human user row.
ALTER TABLE olp.pricing_sources
    ALTER COLUMN created_by DROP NOT NULL;

ALTER TABLE olp.pricing_revisions
    ALTER COLUMN created_by DROP NOT NULL;

-- Scheduled sync configuration and status tracking on pricing sources.
ALTER TABLE olp.pricing_sources
    ADD COLUMN sync_interval_seconds integer,
    ADD COLUMN auto_publish boolean NOT NULL DEFAULT false,
    ADD COLUMN last_sync_at timestamp with time zone,
    ADD COLUMN last_sync_status text,
    ADD COLUMN last_sync_error text,
    ADD COLUMN next_sync_at timestamp with time zone,
    ADD CONSTRAINT pricing_sources_sync_interval_seconds_check
        CHECK (sync_interval_seconds IS NULL OR (sync_interval_seconds >= 60 AND sync_interval_seconds <= 2592000)),
    ADD CONSTRAINT pricing_sources_last_sync_status_check
        CHECK (last_sync_status IS NULL OR last_sync_status = ANY (ARRAY['ok'::text, 'unchanged'::text, 'published'::text, 'error'::text]));

CREATE INDEX pricing_sources_next_sync_idx
    ON olp.pricing_sources (next_sync_at)
    WHERE enabled AND sync_interval_seconds IS NOT NULL;

-- Register the pricing_sync background worker task in worker_task_health.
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
        'pricing_sync'::text
    ]));
