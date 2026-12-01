CREATE TABLE olp.retained_paid_code_usage (
    request_id uuid PRIMARY KEY REFERENCES olp.code_attempts(id) ON DELETE CASCADE,
    charge_complete boolean NOT NULL
);

CREATE OR REPLACE FUNCTION olp.has_pending_resource_usage(owner uuid) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT olp.has_pending_resource_usage_before_code_paid(owner)
        OR EXISTS(SELECT 1 FROM olp.code_attempts a
            WHERE paid_binding_id IS NOT NULL AND state NOT IN ('prepared','aborted')
                AND paid_cost_owners @> ARRAY[owner]
                AND NOT EXISTS(SELECT 1 FROM olp.retained_paid_code_usage r WHERE r.request_id=a.id
                    AND (owner IN (a.paid_provider_id,a.paid_slot_id) OR r.charge_complete))
                AND NOT EXISTS(SELECT 1 FROM olp.attempt_usage_facts f WHERE f.request_id=a.id
                    AND f.usage_complete AND f.estimated_cost IS NOT NULL
                    AND (owner IN (a.paid_provider_id,a.paid_slot_id) OR (f.charge_status<>'billing_uncertain' AND f.charge IS NOT NULL))))
$$;
