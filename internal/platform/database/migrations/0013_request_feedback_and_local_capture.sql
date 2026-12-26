-- Request feedback entries linked to olp.requests and opt-in TTL-bounded local
-- payload retention for redacted capture records.

CREATE TABLE olp.request_feedback (
    id uuid NOT NULL,
    request_id uuid NOT NULL,
    request_started_at timestamp with time zone NOT NULL,
    trace_id bytea,
    value double precision NOT NULL,
    weight double precision DEFAULT 1 NOT NULL,
    source text DEFAULT 'api'::text NOT NULL,
    metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT request_feedback_pkey PRIMARY KEY (id),
    CONSTRAINT request_feedback_request_fkey FOREIGN KEY (request_id, request_started_at)
        REFERENCES olp.requests (id, started_at) ON DELETE CASCADE,
    CONSTRAINT request_feedback_trace_id_check CHECK ((trace_id IS NULL) OR (octet_length(trace_id) = 16)),
    CONSTRAINT request_feedback_value_check CHECK ((value >= -10) AND (value <= 10)),
    CONSTRAINT request_feedback_weight_check CHECK ((weight >= 0) AND (weight <= 1)),
    CONSTRAINT request_feedback_source_check CHECK ((length(source) >= 1) AND (length(source) <= 64)),
    CONSTRAINT request_feedback_metadata_check CHECK ((jsonb_typeof(metadata) = 'object'::text) AND (octet_length(metadata::text) <= 8192))
);

CREATE INDEX request_feedback_request_idx
    ON olp.request_feedback USING btree (request_id, request_started_at, created_at DESC, id DESC);

CREATE INDEX request_feedback_trace_idx
    ON olp.request_feedback USING btree (trace_id)
    WHERE (trace_id IS NOT NULL);

ALTER TABLE olp.capture_policies
    ADD COLUMN local_retention_enabled boolean DEFAULT false NOT NULL,
    ADD COLUMN local_retention_ttl_seconds integer,
    ADD CONSTRAINT capture_policies_local_retention_check CHECK (
        ((NOT local_retention_enabled) AND (local_retention_ttl_seconds IS NULL))
        OR (local_retention_enabled AND (local_retention_ttl_seconds >= 60) AND (local_retention_ttl_seconds <= 2592000))
    );

CREATE TABLE olp.request_captured_payloads (
    request_id uuid NOT NULL,
    policy_id uuid,
    input jsonb,
    output text,
    tool_calls jsonb,
    byte_size integer NOT NULL,
    captured_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT request_captured_payloads_pkey PRIMARY KEY (request_id),
    CONSTRAINT request_captured_payloads_policy_fkey FOREIGN KEY (policy_id)
        REFERENCES olp.capture_policies (id) ON DELETE SET NULL,
    CONSTRAINT request_captured_payloads_byte_size_check CHECK ((byte_size >= 0) AND (byte_size <= 1048576)),
    CONSTRAINT request_captured_payloads_input_check CHECK ((input IS NULL) OR (jsonb_typeof(input) = 'object'::text)),
    CONSTRAINT request_captured_payloads_tool_calls_check CHECK ((tool_calls IS NULL) OR (jsonb_typeof(tool_calls) = 'array'::text))
);

CREATE INDEX request_captured_payloads_expires_at_idx
    ON olp.request_captured_payloads USING btree (expires_at);
