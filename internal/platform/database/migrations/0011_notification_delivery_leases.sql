-- Track time-bounded in-flight delivery leases so workers release database
-- connections before outbound HTTP/SMTP I/O while preventing duplicate sends
-- and serializing incident-keyed deliveries across replicas.
ALTER TABLE olp.notification_deliveries
    ADD COLUMN lease_until timestamptz;

CREATE TABLE olp.notification_incident_leases (
    incident_key text PRIMARY KEY,
    delivery_id uuid NOT NULL REFERENCES olp.notification_deliveries(id) ON DELETE CASCADE,
    leased_until timestamptz NOT NULL
);
