import type { Organization } from '../api';

export function organization(overrides: Partial<Organization> = {}): Organization {
  return {
    id: 'organization-id',
    name: 'Operations',
    etag: 'organization-version',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    created_by: 'owner-id',
    project_count: 1,
    ...overrides
  };
}
