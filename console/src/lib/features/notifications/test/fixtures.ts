import type { AlertFinding, Delivery, Destination, Rule } from '../api';

export function makeDestination(overrides: Partial<Destination> = {}): Destination {
  return {
    id: 'destination-id',
    name: 'Alerts',
    url: 'https://example.test/alerts',
    type: 'webhook',
    configuration: {},
    secret_configured: false,
    enabled: true,
    etag: '018f1234-5678-7abc-8def-0123456789ab',
    project_id: null,
    project_name: null,
    created_at: '2020-01-01T00:00:00Z',
    updated_at: '2020-01-01T00:00:00Z',
    created_by: 'user-id',
    created_by_email: 'user@example.test',
    ...overrides
  };
}

export function makeRule(overrides: Partial<Rule> = {}): Rule {
  const destination = makeDestination();
  return {
    id: 'rule-id',
    name: 'Monitor',
    event: 'worker.stale',
    destination_id: destination.id,
    destination_name: destination.name,
    configuration: {},
    enabled: true,
    etag: '018f1234-5678-7abc-8def-0123456789ac',
    project_id: null,
    project_name: null,
    silence: null,
    subject_id: null,
    subject_kind: null,
    subject_name: null,
    threshold_percent: null,
    window_kind: null,
    created_at: destination.created_at,
    updated_at: destination.updated_at,
    created_by: destination.created_by,
    created_by_email: destination.created_by_email,
    ...overrides
  };
}

export function makeDelivery(overrides: Partial<Delivery> = {}): Delivery {
  const rule = makeRule();
  return {
    id: 'delivery-id',
    rule_id: rule.id,
    rule_name: rule.name,
    event: rule.event,
    status: 'pending',
    attempts: 0,
    created_at: rule.created_at,
    accrued: null,
    credential_version: null,
    credential_version_id: null,
    currency: null,
    delivered_at: null,
    last_attempt_at: null,
    last_error_code: null,
    limit: null,
    project_id: null,
    provider_id: null,
    provider_name: null,
    threshold_percent: null,
    window_id: null,
    ...overrides
  };
}

export function makeAlertFinding(overrides: Partial<AlertFinding> = {}): AlertFinding {
  const rule = makeRule({
    id: 'rule-latency',
    name: 'Default route latency',
    event: 'route.latency',
    destination_id: null,
    destination_name: null
  });
  return {
    id: 'finding-1',
    rule_id: rule.id,
    rule_name: rule.name,
    event: rule.event,
    project_id: 'proj-1',
    project_name: 'Payments',
    subject: 'route-1',
    incident_key: 'route-1:1',
    status: 'open',
    evidence: {
      route_id: 'route-1',
      route_name: 'checkout-gpt4',
      observed: '1420',
      threshold: '1000',
      metric: 'latency'
    },
    etag: '018f1234-5678-7abc-8def-0123456789ad',
    first_triggered_at: '2026-03-01T12:00:00Z',
    last_triggered_at: '2026-03-01T12:05:00Z',
    resolved_at: null,
    triaged_by: null,
    triaged_by_email: null,
    triaged_at: null,
    created_at: '2026-03-01T12:00:00Z',
    updated_at: '2026-03-01T12:05:00Z',
    ...overrides
  };
}
