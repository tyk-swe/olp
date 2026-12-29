import { apiKey } from '../access/api-keys/test/fixtures.js';
import { expect, it } from 'vitest';
import { aggregateBudgetDraft, validateAggregateBudget } from './aggregateBudgetDraft.js';
import {
  budgetGroupDraft,
  validateBudgetGroupChange,
  validateNewBudgetGroup
} from './budget-groups/budgetGroupDraft.js';
import { limitErrors, limitForm, limitsInput } from './limitForm.js';
import { budgetError, budgetForm, budgetInput } from '../access/projects/attributionBudgetPolicy.js';
import { policyError, policyForm, policyInput } from '../access/end-users/policy.js';
import { namedLimitForm, namedLimitsInput } from './namedLimits.js';
import { buildApiKeyPolicyInput, compileApiKeyPolicy, createApiKeyFormState } from '../access/api-keys/apiKeyPolicy.js';

const behavior = {
  enforcement_mode: 'throttle',
  throttle_percent: 25,
  throttle_requests_per_minute: 6,
  throttle_tokens_per_minute: 500,
  rollover_overspend: true,
  rollover_unused_cap: '1.250000000001',
  total_cost_limit: '50',
  budget_duration: '2w'
} as const;

it('round trips a recurring budget through templates, project and attribution budgets and end-user overrides', () => {
  const named = namedLimitForm({ tier: behavior });
  expect(namedLimitsInput(named).tier).toMatchObject(behavior);
  const aggregate = aggregateBudgetDraft(behavior);
  expect(validateAggregateBudget(aggregate)).toMatchObject({ ok: true, value: behavior });
  const attribution = budgetForm({ department: { sales: behavior } });
  expect(budgetError(attribution)).toBe('');
  expect(budgetInput(attribution).department.sales).toMatchObject(behavior);
  const digest = 'a'.repeat(64);
  const policy = policyForm({ defaults: behavior, overrides: { [digest]: behavior } });
  expect(policyError(policy)).toBe('');
  expect(policyInput(policy)).toMatchObject({ defaults: behavior, overrides: { [digest]: behavior } });
});

it('leaves inherited enforcement alone for an end user without local overrides', () => {
  const inherited = limitsInput(limitForm(undefined, ''));
  expect(inherited).not.toHaveProperty('enforcement_mode');
  expect(inherited).not.toHaveProperty('rollover_overspend');
  expect(inherited).not.toHaveProperty('throttle_percent');
});

it.each(['', '0', '100', '1.5', '10e1'])('rejects a throttle percentage of %j', (value) => {
  const form = limitForm(behavior);
  form.throttle_percent = value;
  expect(limitErrors(form).throttle_percent).toContain('1 to 99');
});

it('requires a base or fallback rate and checks both fallback ranges', () => {
  const empty = aggregateBudgetDraft({
    enforcement_mode: 'throttle',
    throttle_percent: 20,
    throttle_requests_per_minute: 2
  });
  expect(validateAggregateBudget(empty)).toMatchObject({
    ok: false,
    fieldErrors: { enforcement_mode: expect.stringContaining('Set a budget') }
  });
  const draft = aggregateBudgetDraft(behavior);
  draft.throttle_requests_per_minute = '';
  draft.throttle_tokens_per_minute = '';
  expect(validateAggregateBudget(draft)).toMatchObject({
    ok: false,
    fieldErrors: { throttle_requests_per_minute: expect.stringContaining('fallback') }
  });
  const local = { ...limitForm(), ...draft, requests_per_minute: '100' };
  expect(limitErrors(local).throttle_requests_per_minute).toBeUndefined();
  local.throttle_tokens_per_minute = '9007199254740992';
  local.throttle_requests_per_minute = '2147483648';
  expect(limitErrors(local).throttle_requests_per_minute).toContain('2147483647');
  expect(limitErrors(local).throttle_tokens_per_minute).toContain('9007199254740991');
});

it('allows zero unused carryover, rejects invalid amounts and excludes lifetime-only budgets', () => {
  const form = limitForm({ ...behavior, rollover_unused_cap: '0' });
  expect(limitsInput(form).rollover_unused_cap).toBe('0');
  form.budget_duration = '';
  expect(limitErrors(form).rollover_overspend).toContain('requires');
  form.rollover_overspend = false;
  expect(limitErrors(form).rollover_unused_cap).toContain('requires');
  form.daily_cost_limit = '30';
  expect(limitErrors(form).rollover_unused_cap).toBeUndefined();
  for (const cap of ['-1', 'NaN', '1.1234567890123', '1000000000000']) {
    form.rollover_unused_cap = cap;
    expect(limitErrors(form).rollover_unused_cap).toContain('non-negative');
  }
});

it('clears throttle and rollover values explicitly in group and API key updates', () => {
  const draft = { ...budgetGroupDraft(), ...limitForm(behavior), name: 'Shared' };
  expect(validateNewBudgetGroup(draft)).toMatchObject({ ok: true, value: behavior });
  draft.enforcement_mode = 'hard';
  draft.rollover_overspend = false;
  draft.rollover_unused_cap = '';
  const cleared = {
    enforcement_mode: 'hard',
    throttle_percent: null,
    throttle_requests_per_minute: null,
    throttle_tokens_per_minute: null,
    rollover_overspend: false,
    rollover_unused_cap: null
  };
  expect(validateBudgetGroupChange(draft)).toMatchObject({ ok: true, value: cleared });
  const form = {
    ...createApiKeyFormState(),
    name: 'Test',
    allowAllRoutes: true,
    enforcementMode: 'throttle' as const,
    throttle_percent: '25',
    throttle_requests_per_minute: '6',
    throttle_tokens_per_minute: '500',
    rollover_overspend: true,
    rollover_unused_cap: '1.250000000001',
    totalCostLimit: '50',
    budgetDuration: '2w'
  };
  expect(compileApiKeyPolicy(form, { kind: 'create' })).toMatchObject({ ok: true, value: { input: behavior } });
  expect(compileApiKeyPolicy({ ...form, throttle_percent: '100' }, { kind: 'create' })).toMatchObject({
    ok: false,
    fieldErrors: { throttle_percent: expect.any(String) }
  });
  expect(
    buildApiKeyPolicyInput(
      { ...form, enforcementMode: 'hard', rollover_overspend: false, rollover_unused_cap: '' },
      apiKey(behavior)
    )
  ).toMatchObject(cleared);
});
