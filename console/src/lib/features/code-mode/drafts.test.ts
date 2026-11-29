import { describe, expect, it } from 'vitest';
import {
  validateAccount,
  validateBudget,
  validatePool,
  validateRoute
} from './drafts';

describe('code-mode draft validation', () => {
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
    if (!checked.ok)
      expect(checked.formError).toContain('daily or monthly token limit');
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
    if (!checked.ok) expect(checked.formError).toContain('at most 100');
  });

  it('validates account models without throwing', () => {
    const checked = validateAccount({
      projectId: 'project',
      name: 'Team',
      providerId: 'provider',
      credentialId: 'cred',
      models: 'invalid*',
      qwenTokenPlan: false,
      cycleAnchor: '',
      maxConcurrency: undefined,
      enabled: true,
      extraUsageAdapter: null,
      extraUsage: '',
      recordedExtraUsage: null
    });
    expect(checked.ok).toBe(false);
    if (!checked.ok)
      expect(checked.formError).toContain('native model identifiers');
  });

  it('validates route slug, aliases, model pools and paid fallback rules', () => {
    const base = {
      projectId: 'project',
      slug: 'team-route',
      poolId: 'pool',
      maxBodyBytes: '',
      models: 'model-a\nmodel-b',
      paidParticipation: false,
      paidTargets: {},
      paidFallbackTargets: {},
      enabled: true,
      modelRewriting: false,
      aliases: '',
      modelPools: '',
      recoveryAttempts: 0,
      chatToCodex: false,
      messagesToCodex: false,
      codexCLIIdentity: false,
      chatToAntigravity: false,
      research: false,
      researchAccount: '',
      researchAccounts: [],
      researchServices: []
    };

    expect(validateRoute({ ...base, slug: 'BAD SLUG' }).ok).toBe(false);
    expect(validateRoute({ ...base, maxBodyBytes: '0' }).ok).toBe(false);
    expect(validateRoute({ ...base, aliases: 'fast=model-a' }).ok).toBe(false);

    const withRewriting = validateRoute({
      ...base,
      modelRewriting: true,
      aliases: 'fast=model-a',
      modelPools: 'fast=model-a,model-b'
    });
    expect(withRewriting.ok).toBe(true);
    if (withRewriting.ok) {
      expect(withRewriting.value.aliases).toEqual({ fast: 'model-a' });
      expect(withRewriting.value.model_pools).toEqual({
        fast: ['model-a', 'model-b']
      });
    }

    const overlappingPaid = validateRoute({
      ...base,
      paidParticipation: true,
      recoveryAttempts: 1,
      paidTargets: {
        'model-a': { provider_id: 'p1', slot_id: 's1' }
      },
      paidFallbackTargets: {
        'model-a': { provider_id: 'p2', slot_id: 's2' }
      }
    });
    expect(overlappingPaid.ok).toBe(false);
    if (!overlappingPaid.ok)
      expect(overlappingPaid.formError).toContain('direct paid selection');
  });
});
