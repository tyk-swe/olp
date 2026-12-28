-- Partial btree index for session lookups across partitioned olp.requests
-- ordered newest-first to match keyset pagination and avoid full partition scans.
CREATE INDEX requests_session_started_at_id_idx
    ON olp.requests USING btree ((attribution->>'session'), started_at DESC, id DESC)
    WHERE (attribution ? 'session');
