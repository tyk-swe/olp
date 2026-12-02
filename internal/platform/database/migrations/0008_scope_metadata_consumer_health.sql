DELETE FROM olp.request_metadata_consumer_health;

ALTER TABLE olp.request_metadata_consumer_health
    DROP COLUMN singleton,
    ADD COLUMN region text PRIMARY KEY;

ALTER TABLE olp.request_metadata_gateway_epochs ADD COLUMN region text;

CREATE VIEW olp.request_metadata_consumer_coverage AS
WITH publishers AS (
    SELECT region,
        bool_or(gracefully_closed_at IS NULL AND stale_detected_at IS NULL) AS producing,
        max(GREATEST(gracefully_closed_at, stale_detected_at))
            FILTER (WHERE persisted > 0 OR stale_detected_at IS NOT NULL) AS last_stop
    FROM olp.request_metadata_gateway_epochs
    WHERE region IS NOT NULL
    GROUP BY region
)
SELECT region, h.pending_events, h.lag_events, h.oldest_pending_at, h.oldest_lagged_at, h.checked_at, p.last_stop,
    COALESCE(p.producing, false) OR (p.last_stop IS NOT NULL AND (h.checked_at IS NULL OR h.checked_at < p.last_stop)) AS needs_checkpoint
FROM olp.request_metadata_consumer_health h FULL JOIN publishers p USING (region);
