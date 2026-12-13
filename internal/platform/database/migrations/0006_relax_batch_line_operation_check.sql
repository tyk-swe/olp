ALTER TABLE olp.batch_settlements
    DROP CONSTRAINT batch_settlements_line_operation_check,
    ADD CONSTRAINT batch_settlements_line_operation_check CHECK ((line_operation = ANY (ARRAY['generation'::text, 'embeddings'::text, 'moderation'::text])));
