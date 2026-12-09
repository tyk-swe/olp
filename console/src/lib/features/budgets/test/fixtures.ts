import type { BudgetGroup } from '#lib/domain/budget-groups/api.js';

export function budgetGroup(overrides: Partial<BudgetGroup> = {}): BudgetGroup {
  return {
    id: 'group',
    name: 'Existing',
    etag: 'version',
    project_id: null,
    project_name: null,
    created_at: '2026-01-01T00:00:00Z',
    created_by: '00000000-0000-4000-8000-000000000001',
    created_by_email: 'owner@example.test',
    updated_at: '2026-01-01T00:00:00Z',
    daily_cost_limit: '10',
    monthly_cost_limit: null,
    cost_basis: 'cost',
    budget: {
      cost_basis: 'cost',
      enforcement_active: true,
      unpriced_attempts: 0,
      daily: { accrued: '0', limit: '10', remaining: null, reset_at: '2026-01-01T00:00:00Z' },
      monthly: { accrued: '0', limit: null, remaining: null, reset_at: '2026-02-01T00:00:00Z' }
    },
    ...overrides
  };
}
