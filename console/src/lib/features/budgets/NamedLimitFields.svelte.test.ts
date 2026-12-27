import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { routes, serve } from '#lib/session/test/transport.js';
import { assertUniqueActionNames } from '#test/a11y.js';
import { mountWithState, setFieldValue } from '#test/mount.js';
import { policyForm, policyInput } from '../access/end-users/policy.js';
import { budgetForm, budgetInput } from '../access/projects/attributionBudgetPolicy.js';
import { keyScopedLimitFields, limitFields } from './limitForm.js';
import NamedLimitFields from './NamedLimitFields.svelte';
import {
  keyScopedNamedLimitsInput,
  namedLimitRow,
  namedLimitRowErrors,
  namedLimitsError,
  namedLimitsInput
} from './namedLimits.js';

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

it('accepts 200-character upstream model IDs without truncation and renders inline per-row validation errors', () => {
  serve(routes({ 'GET /api/v1/provider-models': { items: [] } }), ['read']);
  const longModelId = `anthropic/${'claude-sonnet-4-'.repeat(11)}20250514`;
  expect(longModelId.length).toBeGreaterThanOrEqual(190);
  expect(longModelId.length).toBeLessThanOrEqual(256);

  const row = namedLimitRow(longModelId, { daily_cost_limit: '-5', budget_duration: 'bad' });
  const props = $state({
    form: [row],
    kind: 'model' as const,
    rowErrors: {} as ReturnType<typeof namedLimitRowErrors>
  });

  const { target } = mountWithState(NamedLimitFields, props);
  const modelInput = target.querySelector<HTMLInputElement>('input[role="combobox"]');
  expect(modelInput).not.toBeNull();
  expect(modelInput?.maxLength).toBe(256);
  expect(modelInput?.value).toBe(longModelId);
  expect(keyScopedNamedLimitsInput(props.form)).toHaveProperty(longModelId);

  props.rowErrors = namedLimitRowErrors(props.form, 'model');
  flushSync();

  const dailyInput = [...target.querySelectorAll('label')].find((label) => label.textContent?.trim() === 'Daily budget')
    ?.control as HTMLInputElement;
  const durationInput = [...target.querySelectorAll('label')].find(
    (label) => label.textContent?.trim() === 'Budget duration'
  )?.control as HTMLInputElement;
  expect(dailyInput.getAttribute('aria-invalid')).toBe('true');
  expect(durationInput.getAttribute('aria-invalid')).toBe('true');
});

it('omits hardcoded (USD) from budget labels', () => {
  for (const field of [...limitFields, ...keyScopedLimitFields]) {
    expect(field.label).not.toContain('(USD)');
  }
});

it('notifies onchange when editing LimitFields inputs or template names', () => {
  const onchange = vi.fn();
  const row = namedLimitRow('bad template!', { daily_cost_limit: '-5' });
  const props = $state({
    form: [row],
    kind: 'template' as const,
    rowErrors: namedLimitRowErrors([row], 'template'),
    onchange: () => {
      onchange();
      props.rowErrors = {};
    }
  });

  const { target } = mountWithState(NamedLimitFields, props);
  const nameInput = [...target.querySelectorAll('label')].find((label) => label.textContent?.trim() === 'Template name')
    ?.control as HTMLInputElement;
  const dailyInput = [...target.querySelectorAll('label')].find((label) => label.textContent?.trim() === 'Daily budget')
    ?.control as HTMLInputElement;

  expect(nameInput.getAttribute('aria-invalid')).toBe('true');
  expect(dailyInput.getAttribute('aria-invalid')).toBe('true');

  setFieldValue(dailyInput, '25');
  flushSync();
  expect(onchange).toHaveBeenCalledTimes(1);
  expect(dailyInput.getAttribute('aria-invalid')).toBeNull();

  // Re-apply row error and edit template name input
  props.rowErrors = { [row.id]: { name: 'Enter a valid template name.', limits: {} } };
  flushSync();
  expect(nameInput.getAttribute('aria-invalid')).toBe('true');

  setFieldValue(nameInput, 'valid-template');
  flushSync();
  expect(onchange).toHaveBeenCalledTimes(2);
  expect(nameInput.getAttribute('aria-invalid')).toBeNull();
});

it('gives each repeated limit Remove button a unique accessible name preserving its visible label', () => {
  const form = $state([namedLimitRow('chat-default', windowLimits), namedLimitRow('', windowLimits)]);
  const { target } = mountWithState(NamedLimitFields, { form, kind: 'route' }, { attach: true });

  const removeButtons = target.querySelectorAll<HTMLButtonElement>('[data-remove-limit]');
  expect(removeButtons).toHaveLength(2);
  expect(assertUniqueActionNames(removeButtons)).toEqual(['Remove route limit chat-default', 'Remove route limit 2']);
});
