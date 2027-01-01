import { describe, expect, it } from 'vitest';
import {
  hasActiveKeyGuardrails,
  keyGuardrailsDraft,
  keyGuardrailsPolicy,
  validateKeyGuardrails
} from './keyGuardrailsDraft';

describe('keyGuardrailsDraft', () => {
  it('round-trips a populated policy and clears to null when empty', () => {
    const empty = keyGuardrailsDraft(null);
    expect(keyGuardrailsPolicy(empty)).toBeNull();
    expect(hasActiveKeyGuardrails(null)).toBe(false);

    const draft = keyGuardrailsDraft({
      daily_cost_limit: '50',
      default_daily_cost_limit: '10',
      monthly_cost_limit: '500',
      default_monthly_cost_limit: '100',
      max_requests_per_minute: 60,
      max_expiry_days: 90,
      require_expiry: true,
      forbid_allow_all_routes: true,
      required_attribution_keys: ['cost_center', 'team'],
      name_pattern: '^svc-'
    });
    const result = validateKeyGuardrails(draft);
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.value).toMatchObject({
        daily_cost_limit: '50',
        default_daily_cost_limit: '10',
        monthly_cost_limit: '500',
        default_monthly_cost_limit: '100',
        max_requests_per_minute: 60,
        max_expiry_days: 90,
        require_expiry: true,
        forbid_allow_all_routes: true,
        required_attribution_keys: ['cost_center', 'team'],
        name_pattern: '^svc-'
      });
      expect(hasActiveKeyGuardrails(result.value)).toBe(true);
    }
  });

  it('rejects default cost exceeding ceiling and invalid bounds', () => {
    const draft = keyGuardrailsDraft({
      daily_cost_limit: '10',
      default_daily_cost_limit: '25',
      max_expiry_days: 5000,
      required_attribution_keys: ['team', 'team']
    });
    const result = validateKeyGuardrails(draft);
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.fieldErrors.default_daily_cost_limit).toContain('cannot exceed');
      expect(result.fieldErrors.max_expiry_days).toContain('1 to 3650');
      expect(result.fieldErrors.required_attribution_keys).toContain('duplicate');
    }
  });
});
