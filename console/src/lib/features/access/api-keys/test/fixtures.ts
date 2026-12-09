import type { ApiKey } from '#lib/domain/api-keys/api.js';

export function apiKey(overrides: Partial<ApiKey> = {}): ApiKey {
  return {
    id: 'key-id',
    lookup_id: 'lookup-id',
    name: 'Service',
    etag: '018f1234-5678-7abc-8def-0123456789ab',
    project_id: null,
    project_name: null,
    budget_group_id: null,
    created_by: 'owner',
    created_by_email: 'owner@example.test',
    created_at: '2026-01-01T00:00:00Z',
    allow_provider_state: false,
    allowed_attribution_keys: [],
    allowed_routes: [],
    response_metadata: false,
    regional_limits: {},
    scopes: ['inference'],
    budget: {
      daily: { accrued: '0', limit: null, window_ends_at: '2026-01-02T00:00:00Z' },
      monthly: { accrued: '0', limit: null, window_ends_at: '2026-02-01T00:00:00Z' },
      unpriced_attempts: 0
    },
    ...overrides
  };
}

export const runtimeGeneration = { id: 'generation-id', sequence: 1 };
