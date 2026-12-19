import { describe, expect, it } from 'vitest';
import { validateAccount, validateBudget, validatePool } from '#lib/features/code-mode/drafts.js';
import { poolModels } from './inventory';
import { codeRunnerAccount, codeAccount, codePool } from './test/fixtures';

describe('code-mode draft validation', () => {
  it('preserves assigned weights and defaults only missing values', () => {
    const pool = (weight: number) =>
      validatePool({
        projectId: 'project',
        name: 'Weighted',
        kind: 'shared',
        owner: '',
        accountIds: ['a', 'b'],
        accountWeights: { a: weight, removed: 0 },
        keyIds: []
      });
    for (const weight of [0, -1, 1.5, NaN, 2147483648]) expect(pool(weight).ok).toBe(false);
    expect(pool(2147483647)).toMatchObject({ ok: true, value: { account_weights: { a: 2147483647, b: 1 } } });
  });
  it('rejects a budget with neither daily nor monthly token cap', () => {
    const checked = validateBudget({
      projectId: 'project',
      routeId: '',
      keyId: '',
      daily: '',
      monthly: ' ',
      enabled: true
    });
    expect(checked.ok).toBe(false);
    if (!checked.ok) {
      expect(checked.formError).toContain('daily or monthly token limit');
      expect(checked.fieldErrors.daily).toBeDefined();
      expect(checked.fieldErrors.monthly).toBeDefined();
    }
  });

  it('rejects pools exceeding 100 accounts or explicit keys', () => {
    const ids = Array.from({ length: 101 }, (_, index) => `item-${index}`);
    const checked = validatePool({
      projectId: 'project',
      name: 'Large',
      kind: 'shared',
      owner: '',
      accountIds: ids,
      accountWeights: {},
      keyIds: []
    });
    expect(checked.ok).toBe(false);
    if (!checked.ok) expect(checked.fieldErrors.accountIds).toContain('at most 100');
  });

  it('validates account models without throwing', () => {
    const checked = validateAccount({
      projectId: 'project',
      name: 'Team',
      providerId: 'provider',
      credentialId: 'cred',
      models: ['invalid*'],
      qwenTokenPlan: false,
      cycleAnchor: '',
      maxConcurrency: undefined,
      enabled: true,
      extraUsageAdapter: null,
      extraUsage: '',
      recordedExtraUsage: null
    });
    expect(checked.ok).toBe(false);
    if (!checked.ok) expect(checked.fieldErrors.models).toContain('native model identifiers');

    const realWorld = validateAccount({
      projectId: 'project',
      name: 'Team',
      providerId: 'provider',
      credentialId: 'cred',
      models: ['claude-sonnet-4-5@20250929', 'claude-opus-4-6[1m]'],
      qwenTokenPlan: false,
      cycleAnchor: '',
      maxConcurrency: undefined,
      enabled: true,
      extraUsageAdapter: null,
      extraUsage: '',
      recordedExtraUsage: null
    });
    expect(realWorld.ok).toBe(true);
  });

  it('keeps metered models out of the included pool suggestions', () => {
    const metered = codeRunnerAccount({ models: ['paid'], runner: { billing: 'metered', placement: 'managed' } });
    const included = codeAccount({ id: 'plan', models: ['covered'] });
    const pool = codePool({ account_ids: [metered.id, included.id] });
    expect(poolModels(pool, [metered, included])).toEqual(included.models);
  });
});
