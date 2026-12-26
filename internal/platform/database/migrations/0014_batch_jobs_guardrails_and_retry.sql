-- Support batch job guardrail summaries, parent-to-retry job linkage,
-- and idempotent failed-line retry submissions on olp.batch_settlements.
ALTER TABLE olp.batch_settlements
    ADD COLUMN parent_resource_id uuid,
    ADD COLUMN retry_idempotency_key text,
    ADD COLUMN guardrail_summary jsonb;

CREATE INDEX batch_settlements_parent_resource_idx
    ON olp.batch_settlements USING btree (parent_resource_id)
    WHERE (parent_resource_id IS NOT NULL);

CREATE UNIQUE INDEX batch_settlements_retry_idempotency_idx
    ON olp.batch_settlements USING btree (parent_resource_id, retry_idempotency_key)
    WHERE (retry_idempotency_key IS NOT NULL);
