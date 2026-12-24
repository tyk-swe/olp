-- Partial btree index for trace_id lookups across partitioned olp.requests
-- so operators searching by OpenTelemetry trace_id avoid full partition scans.
CREATE INDEX requests_trace_id_started_at_idx
    ON olp.requests USING btree (trace_id, started_at DESC)
    WHERE (trace_id IS NOT NULL);
