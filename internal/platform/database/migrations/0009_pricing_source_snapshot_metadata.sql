-- Persist snapshot currency and price count so snapshot listings do not need to
-- read or decode TOASTed JSONB document blobs.
ALTER TABLE olp.pricing_source_snapshots
    ADD COLUMN currency text,
    ADD COLUMN price_count integer;

UPDATE olp.pricing_source_snapshots
SET currency = COALESCE(document->>'currency', ''),
    price_count = CASE
        WHEN jsonb_typeof(document->'prices') = 'array' THEN jsonb_array_length(document->'prices')
        ELSE 0
    END
WHERE currency IS NULL OR price_count IS NULL;

ALTER TABLE olp.pricing_source_snapshots
    ALTER COLUMN currency SET NOT NULL,
    ALTER COLUMN price_count SET NOT NULL,
    ADD CONSTRAINT pricing_source_snapshots_price_count_check CHECK (price_count >= 0);
