-- Make external destinations optional on notification rules so rules can
-- generate in-app alert findings without configuring a webhook or chat channel,
-- add a dedicated stateful alert_findings store, and seed default in-app
-- monitoring rules for high-signal events.

ALTER TABLE olp.notification_rules
    ALTER COLUMN destination_id DROP NOT NULL,
    ADD COLUMN seeded_default boolean NOT NULL DEFAULT false;

CREATE UNIQUE INDEX notification_rules_budget_in_app_key
    ON olp.notification_rules (subject_kind, subject_id, window_kind, threshold_percent)
    WHERE event = 'budget.threshold' AND destination_id IS NULL;

CREATE UNIQUE INDEX notification_rules_key_event_in_app
    ON olp.notification_rules (event, subject_id)
    WHERE event = 'key.expiring' AND destination_id IS NULL;

CREATE UNIQUE INDEX notification_rules_provider_event_in_app
    ON olp.notification_rules (event)
    WHERE event = 'provider.grant.lapsed' AND destination_id IS NULL;

CREATE TABLE olp.alert_findings (
    id uuid NOT NULL PRIMARY KEY,
    rule_id uuid NOT NULL REFERENCES olp.notification_rules(id) ON DELETE CASCADE,
    event text NOT NULL,
    project_id uuid REFERENCES olp.projects(id) ON DELETE CASCADE,
    subject text NOT NULL,
    incident_key text NOT NULL,
    status text NOT NULL DEFAULT 'open',
    evidence jsonb NOT NULL DEFAULT '{}'::jsonb,
    etag uuid NOT NULL,
    first_triggered_at timestamptz NOT NULL DEFAULT now(),
    last_triggered_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    triaged_by uuid REFERENCES olp.users(id),
    triaged_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT alert_findings_event_check CHECK ((event = ANY (ARRAY['budget.threshold'::text, 'provider.grant.lapsed'::text, 'key.expiring'::text, 'budget.exhausted'::text, 'provider.circuit.open'::text, 'provider.circuit.closed'::text, 'provider.error_rate'::text, 'route.latency'::text, 'provider.credential.failing'::text, 'model.retirement'::text, 'runtime.install_failed'::text, 'worker.stale'::text, 'report.spend'::text, 'spend.spike'::text]))),
    CONSTRAINT alert_findings_status_check CHECK ((status = ANY (ARRAY['open'::text, 'resolved'::text, 'dismissed'::text]))),
    CONSTRAINT alert_findings_subject_check CHECK ((length(subject) <= 512)),
    CONSTRAINT alert_findings_incident_key_check CHECK ((length(incident_key) >= 1 AND length(incident_key) <= 512)),
    CONSTRAINT alert_findings_evidence_check CHECK ((jsonb_typeof(evidence) = 'object'::text)),
    CONSTRAINT alert_findings_rule_incident_key UNIQUE (rule_id, incident_key)
);

CREATE INDEX alert_findings_status_id_idx
    ON olp.alert_findings (status, id DESC);

CREATE INDEX alert_findings_open_project_idx
    ON olp.alert_findings (project_id)
    WHERE status = 'open';

CREATE INDEX alert_findings_event_id_idx
    ON olp.alert_findings (event, id DESC);

-- Stay within the existing evaluator limit (notifications.EvaluatedRuleLimit).
-- Budget thresholds, key reminders and grant lapse events use separate workers.
-- Seed default installation-wide in-app rules for existing installations when a
-- user exists and no rule for that event is already present.
INSERT INTO olp.notification_rules (id, name, project_id, event, destination_id, enabled, etag, created_by, configuration, seeded_default)
SELECT uuidv7(), defaults.name, NULL, defaults.event, NULL, true, uuidv7(), actor.id, defaults.configuration::jsonb, true
FROM (
    VALUES
        ('Default provider error rate', 'provider.error_rate', '{"window_seconds":300,"minimum_samples":20,"threshold":"0.1","recovery_threshold":"0.05","cooldown_seconds":900}'),
        ('Default route latency', 'route.latency', '{"window_seconds":300,"minimum_samples":20,"threshold":"1000","recovery_threshold":"800","cooldown_seconds":900,"metric":"latency"}'),
        ('Default model retirement', 'model.retirement', '{"lead_days":30,"cooldown_seconds":900}')
) AS defaults(name, event, configuration)
CROSS JOIN (
    SELECT id FROM olp.users ORDER BY CASE WHEN role = 'owner' THEN 0 ELSE 1 END, created_at ASC LIMIT 1
) AS actor
WHERE NOT EXISTS (
    SELECT 1 FROM olp.notification_rules r
    WHERE r.event = defaults.event AND r.project_id IS NULL
)
ORDER BY defaults.event
LIMIT (SELECT GREATEST(0, 1000 - count(*)) FROM olp.notification_rules
       WHERE event NOT IN ('budget.threshold','key.expiring','provider.grant.lapsed'));

-- Seed default project-scoped spend spike rules for existing projects.
INSERT INTO olp.notification_rules (id, name, project_id, event, destination_id, enabled, etag, created_by, configuration, seeded_default)
SELECT uuidv7(), 'Default daily spend spike', p.id, 'spend.spike', NULL, true, uuidv7(), p.created_by,
       '{"baseline_days":14,"minimum_history_days":7,"increase_percent":"50","minimum_increase":"10"}'::jsonb, true
FROM olp.projects p
WHERE NOT EXISTS (
    SELECT 1 FROM olp.notification_rules r
    WHERE r.event = 'spend.spike' AND r.project_id = p.id
)
ORDER BY p.created_at, p.id
LIMIT (SELECT GREATEST(0, 1000 - count(*)) FROM olp.notification_rules
       WHERE event NOT IN ('budget.threshold','key.expiring','provider.grant.lapsed'));
