import { describe, expect, it } from 'vitest';
import {
  aliasesToRows,
  modelPoolsToRows,
  parseModelTokens,
  validateAccount,
  validateBudget,
  validatePool,
  validateRoute
} from './drafts';
import { buildCodeDirectory, poolAdapters, poolModels } from './inventory';
import {
  accountStatusBadge,
  adapterLabel,
  routeStatusBadge,
  suggestRouteSlug
} from './presentation';
import type { CodeAccount, CodePool, CodeRoute } from './api';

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
    if (!checked.ok)
      expect(checked.fieldErrors.accountIds).toContain('at most 100');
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
    if (!checked.ok)
      expect(checked.fieldErrors.models).toContain('native model identifiers');
  });

  it('validates route slug, structured aliases, model pools and paid fallback rules', () => {
    const base = {
      projectId: 'project',
      slug: 'team-route',
      poolId: 'pool',
      maxBodyBytes: '',
      models: ['model-a', 'model-b'],
      paidParticipation: false,
      paidTargets: {},
      paidFallbackTargets: {},
      enabled: true,
      modelRewriting: false,
      aliases: aliasesToRows({}),
      modelPools: modelPoolsToRows({}),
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

    const badSlug = validateRoute({ ...base, slug: 'BAD SLUG' });
    expect(badSlug.ok).toBe(false);
    if (!badSlug.ok) expect(badSlug.fieldErrors.slug).toBeDefined();

    const badBody = validateRoute({ ...base, maxBodyBytes: '0' });
    expect(badBody.ok).toBe(false);
    if (!badBody.ok) expect(badBody.fieldErrors.maxBodyBytes).toBeDefined();

    const aliasesDisabled = validateRoute({
      ...base,
      aliases: aliasesToRows({ fast: 'model-a' })
    });
    expect(aliasesDisabled.ok).toBe(false);
    if (!aliasesDisabled.ok)
      expect(aliasesDisabled.fieldErrors.aliases).toContain('rewriting');

    const withRewriting = validateRoute({
      ...base,
      modelRewriting: true,
      aliases: aliasesToRows({ fast: 'model-a' }),
      modelPools: modelPoolsToRows({ fast: ['model-a', 'model-b'] })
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
      expect(overlappingPaid.fieldErrors.paidTargets).toContain(
        'direct paid selection'
      );
  });

  it('derives pool models, adapters, status badges, and directory names', () => {
    expect(parseModelTokens('gpt-5.4, gpt-5.4-mini\ngpt-5.4')).toEqual([
      'gpt-5.4',
      'gpt-5.4-mini'
    ]);
    expect(adapterLabel('claude')).toBe('Claude');
    expect(suggestRouteSlug('Team Codex Pro!')).toBe('team-codex-pro');

    const account = {
      id: 'acc-1',
      name: 'Primary Codex',
      adapter: 'codex',
      models: ['gpt-5.4', 'gpt-5.4-mini'],
      enabled: true,
      eligible: true,
      draining: false,
      grant_state: 'active'
    } as unknown as CodeAccount;
    const pool = {
      id: 'pool-1',
      name: 'Eng Pool',
      kind: 'personal',
      account_ids: ['acc-1'],
      api_key_ids: []
    } as unknown as CodePool;
    const route = {
      id: 'route-1',
      slug: 'team-coding',
      enabled: true,
      revision: 2,
      published_at: '2026-12-01T00:00:00Z',
      has_unpublished_changes: true
    } as unknown as CodeRoute;

    expect(poolModels(pool, [account])).toEqual(['gpt-5.4', 'gpt-5.4-mini']);
    expect(poolAdapters(pool, [account])).toEqual(['codex']);
    expect(accountStatusBadge(account)).toEqual({
      label: 'Eligible',
      tone: 'success'
    });
    expect(routeStatusBadge(route)).toEqual({
      label: 'Unpublished changes · Rev 2',
      tone: 'warning'
    });
    expect(
      routeStatusBadge({
        ...route,
        enabled: false,
        has_unpublished_changes: true
      })
    ).toEqual({
      label: 'Pending disable · Rev 2',
      tone: 'warning'
    });
    expect(
      routeStatusBadge({
        ...route,
        enabled: false,
        has_unpublished_changes: false
      })
    ).toEqual({
      label: 'Disabled · Rev 2',
      tone: 'neutral'
    });
    const dir = buildCodeDirectory({
      accounts: [account],
      pools: [pool],
      routes: [route]
    });
    expect(dir.pools.get('pool-1')?.name).toBe('Eng Pool');
  });
});
