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
