-- Add inline redacted before/after JSONB diff columns (64 KiB cap) and
-- partial indexes for management token and source IP filtering on olp.audit.
ALTER TABLE olp.audit
    ADD COLUMN before_value jsonb,
    ADD COLUMN after_value jsonb,
    ADD CONSTRAINT audit_before_value_size_check CHECK (
        before_value IS NULL OR octet_length(before_value::text) <= 65536
    ),
    ADD CONSTRAINT audit_after_value_size_check CHECK (
        after_value IS NULL OR octet_length(after_value::text) <= 65536
    );

CREATE INDEX audit_actor_management_token_id_idx
    ON olp.audit (actor_management_token_id, id DESC)
    WHERE actor_management_token_id IS NOT NULL;

CREATE INDEX audit_source_ip_idx
    ON olp.audit (source_ip, id DESC)
    WHERE source_ip IS NOT NULL;
