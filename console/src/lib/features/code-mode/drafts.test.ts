import { describe, expect, it } from 'vitest';
import { aliasesToRows, modelPoolsToRows, validateRoute } from '#lib/features/code-mode/routes/routeDraft.js';
import { parseModelTokens, validateAccount, validateBudget, validatePool } from '#lib/features/code-mode/drafts.js';
import { buildCodeDirectory, poolAdapters, poolModels } from './inventory';
import { accountStatusBadge, routeStatusBadge, suggestRouteSlug } from './presentation';
import { codeAccount, codePool, codeRoute } from './test/fixtures';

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
      codexCLIIdentity: false,
      translation: false,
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

    const aliasesDisabled = validateRoute({ ...base, aliases: aliasesToRows({ fast: 'model-a' }) });
    expect(aliasesDisabled.ok).toBe(false);
    if (!aliasesDisabled.ok) expect(aliasesDisabled.fieldErrors.aliases).toContain('rewriting');

    const withRewriting = validateRoute({
      ...base,
      modelRewriting: true,
      aliases: aliasesToRows({ fast: 'model-a' }),
      modelPools: modelPoolsToRows({ fast: ['model-a', 'model-b'] })
    });
    expect(withRewriting.ok).toBe(true);
    if (withRewriting.ok) {
      expect(withRewriting.value.aliases).toEqual({ fast: 'model-a' });
      expect(withRewriting.value.model_pools).toEqual({ fast: ['model-a', 'model-b'] });
    }

    const overlappingPaid = validateRoute({
      ...base,
      paidParticipation: true,
      recoveryAttempts: 1,
      paidTargets: { 'model-a': { provider_id: 'p1', slot_id: 's1' } },
      paidFallbackTargets: { 'model-a': { provider_id: 'p2', slot_id: 's2' } }
    });
    expect(overlappingPaid.ok).toBe(false);
    if (!overlappingPaid.ok) expect(overlappingPaid.fieldErrors.paidTargets).toContain('direct paid selection');
  });

  it('limits runner suggestions to current models approved for the selected pool', () => {
    const runner = codeAccount({
      credential_id: null,
      adapter: 'magpie-chat-' + 'a'.repeat(32),
      models: ['private', 'shared'],
      runner: {
        billing: 'included',
        placement: 'paired',
        provider: 'sample',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const native = codeAccount({ id: 'native', models: ['native'] });
    const accounts = [runner, native];
    const pool = codePool({ account_ids: accounts.map((account) => account.id) });
    expect(poolModels(pool, accounts)).toEqual(['private', 'shared', 'native']);
    expect(poolModels({ ...pool, runner_models: { [runner.id]: ['shared', 'removed'] } }, accounts)).toEqual([
      'shared',
      'native'
    ]);
    const disconnected = { ...pool, runner_models: {} };
    expect(poolModels(disconnected, accounts)).toEqual(['native']);
    expect(poolAdapters(disconnected, accounts)).toEqual([native.adapter]);
  });

  it('keeps metered models out of the included pool suggestions', () => {
    const metered = codeAccount({
      credential_id: null,
      models: ['paid'],
      runner: {
        billing: 'metered',
        placement: 'managed',
        provider: 'sample',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const included = codeAccount({ id: 'plan', models: ['covered'] });
    const pool = codePool({ account_ids: [metered.id, included.id] });
    expect(poolModels(pool, [metered, included])).toEqual(included.models);
  });

  it('derives pool models, adapters, status badges, and directory names', () => {
    expect(parseModelTokens('gpt-5.4, gpt-5.4-mini\ngpt-5.4')).toEqual(['gpt-5.4', 'gpt-5.4-mini']);
    expect(suggestRouteSlug('Team Codex Pro!')).toBe('team-codex-pro');

    const account = codeAccount({ name: 'Primary Codex', models: ['gpt-5.4', 'gpt-5.4-mini'] });
    const pool = codePool({ name: 'Eng Pool' });
    const route = codeRoute({ revision: 2, has_unpublished_changes: true });

    expect(poolModels(pool, [account])).toEqual(['gpt-5.4', 'gpt-5.4-mini']);
    expect(poolAdapters(pool, [account])).toEqual(['codex']);
    expect(accountStatusBadge(account)).toEqual({ label: 'Eligible', tone: 'success' });
    expect(routeStatusBadge(route)).toEqual({ label: 'Unpublished changes · Rev 2', tone: 'warning' });
    expect(routeStatusBadge({ ...route, enabled: false, has_unpublished_changes: true })).toEqual({
      label: 'Pending disable · Rev 2',
      tone: 'warning'
    });
    expect(routeStatusBadge({ ...route, enabled: false, has_unpublished_changes: false })).toEqual({
      label: 'Disabled · Rev 2',
      tone: 'neutral'
    });
    const dir = buildCodeDirectory({ accounts: [account], pools: [pool], routes: [route] });
    expect(dir.pools.get('pool-1')?.name).toBe('Eng Pool');
  });
});
