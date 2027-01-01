-- Per-request payload capture opt-out flag on request history and policy-level
-- lock-on override on capture policies.

ALTER TABLE olp.capture_policies
    ADD COLUMN allow_client_opt_out boolean DEFAULT true NOT NULL;

ALTER TABLE olp.requests
    ADD COLUMN payload_opted_out boolean DEFAULT false NOT NULL;
