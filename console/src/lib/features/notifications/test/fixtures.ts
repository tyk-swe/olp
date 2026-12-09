import type { NotificationDelivery, NotificationDestination, NotificationRule } from '../api';

export function notificationDestination(overrides: Partial<NotificationDestination> = {}): NotificationDestination {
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

export function notificationRule(overrides: Partial<NotificationRule> = {}): NotificationRule {
  const destination = notificationDestination();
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

export function notificationDelivery(overrides: Partial<NotificationDelivery> = {}): NotificationDelivery {
  const rule = notificationRule();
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
