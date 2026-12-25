import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import { policyForm, policyInput } from '../access/end-users/policy.js';
import { budgetForm, budgetInput } from '../access/projects/attributionBudgetPolicy.js';
import NamedLimitFields from './NamedLimitFields.svelte';
import { keyScopedNamedLimitsInput, namedLimitRow, namedLimitsError, namedLimitsInput } from './namedLimits.js';

const windowLimits = { total_cost_limit: '45', budget_duration: '10d' };

it.each(['route', 'model'] as const)('renders and saves lifetime limits for API key %s entries', (kind) => {
  const form = $state([namedLimitRow('chat', windowLimits)]);
  const { target } = mountWithState(NamedLimitFields, { form, kind });
  expect(target.textContent).toContain('Total / lifetime budget');
  expect(target.textContent).toContain('Budget duration');
  expect(keyScopedNamedLimitsInput(form).chat).toMatchObject(windowLimits);
  form[0].limits.total_cost_limit = '';
  expect(namedLimitsError(form, kind)).toContain('requires a total');
});

it('omits lifetime controls and ignores stale window fields on templates, end users and attribution budgets', () => {
  const form = $state([namedLimitRow('shared', windowLimits)]);
  const { target } = mountWithState(NamedLimitFields, { form, kind: 'template' });
  expect(target.textContent).not.toContain('Total / lifetime budget');
  expect(target.textContent).not.toContain('Budget duration');
  const policy = policyForm();
  policy.enabled = true;
  policy.defaults = form[0].limits;
  policy.overrides.push({ id: 'one', digest: 'a'.repeat(64), limits: form[0].limits });
  const attribution = budgetForm({ team: { core: { daily_cost_limit: '5' } } });
  Object.assign(attribution[0].limits, windowLimits);
  for (const value of [namedLimitsInput(form), policyInput(policy), budgetInput(attribution)]) {
    expect(JSON.stringify(value)).not.toContain('total_cost_limit');
    expect(JSON.stringify(value)).not.toContain('budget_duration');
  }
});
