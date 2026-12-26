-- Btree index for trace_id lookups on olp.trace_spans so trace waterfall
-- queries retrieve spans in chronological order without scanning the table.
CREATE INDEX trace_spans_trace_id_started_nanos_idx
    ON olp.trace_spans USING btree (trace_id, started_nanos ASC, id ASC);
