import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import ApiKeyRateFields from './ApiKeyRateFields.svelte';
import { createApiKeyFormState } from './apiKeyPolicy.js';

it('renders a non-control label while budget groups are pending and links label to select once loaded', () => {
  const props = $state({
    form: createApiKeyFormState(),
    errors: {},
    canManage: true,
    groups: { isPending: true as boolean, data: undefined },
    matchingGroups: [] as Array<{ id: string; name: string }>
  });

  const { target } = mountWithState(ApiKeyRateFields, props as never);

  // Pending state: no orphaned <label for="budget-group">
  expect(target.querySelector('label[for="budget-group"]')).toBeNull();
  const fieldLabel = target.querySelector<HTMLElement>('.budget-inputs .form-field > span.field-label');
  expect(fieldLabel?.textContent?.trim()).toBe('Shared budget group (optional)');
  expect(target.querySelector('select#budget-group')).toBeNull();

  // Every rendered <label for> points to an existing control
  for (const label of target.querySelectorAll('label[for]')) {
    const targetId = label.getAttribute('for');
    expect(targetId).toBeTruthy();
    expect(target.querySelector(`#${CSS.escape(targetId!)}`)).not.toBeNull();
  }

  // Loaded state: <label for="budget-group"> binds to <select id="budget-group">
  props.groups = { isPending: false, data: undefined };
  props.matchingGroups = [{ id: 'grp-1', name: 'Engineering' }];
  flushSync();

  const label = target.querySelector<HTMLLabelElement>('label[for="budget-group"]');
  const select = target.querySelector<HTMLSelectElement>('select#budget-group');
  expect(label?.textContent?.trim()).toBe('Shared budget group (optional)');
  expect(select).not.toBeNull();
  expect(label?.getAttribute('for')).toBe(select?.id);
  expect(target.querySelector('.budget-inputs .form-field > span.field-label')).toBeNull();
});

it('disables Budget duration with helper text when Total / lifetime cost budget is blank and enables it once set', () => {
  const props = $state({
    form: createApiKeyFormState(),
    errors: {},
    canManage: true,
    groups: { isPending: false, data: [] },
    matchingGroups: [] as Array<{ id: string; name: string }>
  });

  const { target } = mountWithState(ApiKeyRateFields, props as never);
  const totalInput = [...target.querySelectorAll('label')].find(
    (label) => label.textContent?.trim() === 'Total / lifetime cost budget'
  )?.control as HTMLInputElement;
  const durationInput = [...target.querySelectorAll('label')].find(
    (label) => label.textContent?.trim() === 'Budget duration'
  )?.control as HTMLInputElement;

  expect(totalInput).toBeInstanceOf(HTMLInputElement);
  expect(durationInput).toBeInstanceOf(HTMLInputElement);
  expect(durationInput.disabled).toBe(true);
  expect(target.textContent).toContain('Set a total budget to enable custom duration.');

  totalInput.value = '250.00';
  totalInput.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();

  expect(durationInput.disabled).toBe(false);
  expect(target.textContent).toContain('Custom rolling window for the total budget');

  durationInput.value = '30d';
  durationInput.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();
  expect(props.form.budgetDuration).toBe('30d');

  totalInput.value = '';
  totalInput.dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();

  expect(durationInput.disabled).toBe(true);
  expect(props.form.budgetDuration).toBe('');
});

it('keeps only the 3 core budget/limit controls outside disclosures and shows configured-count badges', () => {
  const form = createApiKeyFormState();
  form.tokensPerMinute = '50000';
  form.dailyCostLimit = '25.00';
  form.runLimits = { max_iterations: 8, max_run_cost: '2.50' };

  const props = $state({
    form,
    errors: {},
    canManage: true,
    groups: { isPending: false, data: [] },
    matchingGroups: [] as Array<{ id: string; name: string }>
  });

  const { target } = mountWithState(ApiKeyRateFields, props as never);

  const topLevelControls = [...target.querySelectorAll('input, select')].filter((el) => !el.closest('details'));
  expect(topLevelControls).toHaveLength(3);

  const disclosures = [...target.querySelectorAll('details')];
  expect(disclosures).toHaveLength(2);
  expect(disclosures[0]?.open).toBe(false);
  expect(disclosures[0]?.querySelector('summary')?.textContent).toContain('Additional rate & budget limits');
  expect(disclosures[0]?.querySelector('summary .badge')?.textContent?.trim()).toBe('2 configured');

  expect(disclosures[1]?.open).toBe(false);
  expect(disclosures[1]?.querySelector('summary')?.textContent).toContain('Workflow run limits');
  expect(disclosures[1]?.querySelector('summary .badge')?.textContent?.trim()).toBe('2 configured');
});
