-- Stored generated full-text search vector and GIN index on locally retained
-- redacted request payloads. Keeps the existing expires_at btree index intact.

ALTER TABLE olp.request_captured_payloads
    ADD COLUMN search_vector tsvector GENERATED ALWAYS AS (
        jsonb_to_tsvector('english', coalesce(input, '{}'::jsonb), '["string"]') ||
        to_tsvector('english', coalesce(output, '')) ||
        jsonb_to_tsvector('english', coalesce(tool_calls, '[]'::jsonb), '["string"]')
    ) STORED;

CREATE INDEX request_captured_payloads_search_vector_idx
    ON olp.request_captured_payloads USING gin (search_vector);
