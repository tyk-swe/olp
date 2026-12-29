-- Partial GIN index for guardrail_decisions containment lookups across partitioned
-- olp.requests, accelerating filtered request searches and guardrail analytics.
CREATE INDEX requests_guardrail_decisions_gin_idx
    ON olp.requests USING gin (guardrail_decisions jsonb_path_ops)
    WHERE (guardrail_decisions <> '[]'::jsonb);
