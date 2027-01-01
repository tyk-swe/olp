-- Scheduled API key rotation with sealed one-time secret handoff and key.rotated notifications.

ALTER TABLE olp.secrets
    DROP CONSTRAINT secrets_purpose_check,
    ADD CONSTRAINT secrets_purpose_check CHECK ((purpose = ANY (ARRAY[
        'provider_credential'::text,
        'provider_continuation'::text,
        'mfa_totp'::text,
        'mfa_webauthn'::text,
        'notification_secret'::text,
        'mutation_replay'::text,
        'oidc_client'::text,
        'oidc_flow'::text,
        'media_job_source'::text,
        'provider_grant_refresh'::text,
        'grant_enrollment'::text,
        'saml_key'::text,
        'saml_flow'::text,
        'sink_credential'::text,
        'mcp_credential'::text,
        'billing_credential'::text,
        'guardrail_credential'::text,
        'provider_upload_session'::text,
        'response_cache'::text,
        'agent_credential'::text,
        'mcp_grant_access'::text,
        'mcp_grant_refresh'::text,
        'mcp_grant_enrollment'::text,
        'mcp_delegation_signing'::text,
        'mcp_entra_client'::text,
        'workflow_continuation'::text,
        'rotated_api_key_secret'::text
    ])));

ALTER TABLE olp.notification_rules
    DROP CONSTRAINT notification_rules_event_check,
    ADD CONSTRAINT notification_rules_event_check CHECK ((event = ANY (ARRAY[
        'budget.threshold'::text,
        'provider.grant.lapsed'::text,
        'key.expiring'::text,
        'key.rotated'::text,
        'budget.exhausted'::text,
        'provider.circuit.open'::text,
        'provider.circuit.closed'::text,
        'provider.error_rate'::text,
        'route.latency'::text,
        'provider.credential.failing'::text,
        'model.retirement'::text,
        'runtime.install_failed'::text,
        'worker.stale'::text,
        'report.spend'::text,
        'spend.spike'::text
    ]))),
    DROP CONSTRAINT notification_rules_subject_check,
    ADD CONSTRAINT notification_rules_subject_check CHECK (
        CASE event
            WHEN 'budget.threshold'::text THEN (num_nonnulls(subject_kind, subject_id, window_kind, threshold_percent) = 4)
            WHEN 'key.expiring'::text THEN ((NOT (subject_kind IS DISTINCT FROM 'api_key'::text)) AND (subject_id IS NOT NULL) AND (num_nonnulls(window_kind, threshold_percent) = 0))
            WHEN 'spend.spike'::text THEN ((project_id IS NOT NULL) AND (num_nonnulls(subject_kind, subject_id, window_kind, threshold_percent) = 0))
            ELSE ((num_nonnulls(subject_kind, subject_id, window_kind, threshold_percent) = 0) AND ((event = ANY (ARRAY['budget.exhausted'::text, 'route.latency'::text, 'report.spend'::text, 'model.retirement'::text, 'key.rotated'::text])) OR (project_id IS NULL)))
        END
    );

ALTER TABLE olp.alert_findings
    DROP CONSTRAINT alert_findings_event_check,
    ADD CONSTRAINT alert_findings_event_check CHECK ((event = ANY (ARRAY[
        'budget.threshold'::text,
        'provider.grant.lapsed'::text,
        'key.expiring'::text,
        'key.rotated'::text,
        'budget.exhausted'::text,
        'provider.circuit.open'::text,
        'provider.circuit.closed'::text,
        'provider.error_rate'::text,
        'route.latency'::text,
        'provider.credential.failing'::text,
        'model.retirement'::text,
        'runtime.install_failed'::text,
        'worker.stale'::text,
        'report.spend'::text,
        'spend.spike'::text
    ])));

ALTER TABLE olp.worker_task_health
    DROP CONSTRAINT worker_task_health_task_check,
    ADD CONSTRAINT worker_task_health_task_check CHECK (task = ANY (ARRAY[
        'request_metadata_consumer'::text,
        'maintenance'::text,
        'cost_reconciliation'::text,
        'request_metadata_gateway_epoch_detection'::text,
        'media_reconciliation'::text,
        'notification_delivery'::text,
        'grant_refresh'::text,
        'health_probes'::text,
        'export_delivery'::text,
        'managed_export_delivery'::text,
        'focus_export'::text,
        'billing_import'::text,
        'batch_settlement'::text,
        'execution_debits'::text,
        'retained_settlement'::text,
        'code_allowance_read'::text,
        'pricing_sync'::text,
        'key_rotation'::text
    ]));

CREATE INDEX api_keys_auto_rotate_due_idx
    ON olp.api_keys (COALESCE(rotated_at, created_at), id)
    WHERE revoked_at IS NULL
      AND workload_issuer_id IS NULL
      AND COALESCE((policy->>'auto_rotate')::boolean, false);
