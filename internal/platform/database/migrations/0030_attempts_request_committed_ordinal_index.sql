-- Composite btree index on olp.attempts for set-based DISTINCT ON upstream_model
-- lookups per matched request ordered by committed DESC, ordinal DESC.
CREATE INDEX attempts_request_committed_ordinal_idx
    ON olp.attempts USING btree (request_id, request_started_at, committed DESC, ordinal DESC);
