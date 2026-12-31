import { flushSync, tick } from 'svelte';
import { expect, it } from 'vitest';
import { findControl, mountWithState } from '#test/mount.js';
import StripeMeterFields from './StripeMeterFields.svelte';

it('associates visible compact labels with Stripe customer mapping controls', () => {
  const delivery = $state({
    type: 'stripe_meter' as const,
    streams: ['metering'] as ['metering'],
    format: 'stripe' as const,
    stripeEvent: 'olp.charge',
    stripeValue: 'cost_cents',
    stripeCustomerKey: 'olp_project',
    stripeValueKey: 'olp_value',
    customers: [{ project: 'proj-1', customer: 'cus_123' }]
  });
  const { target } = mountWithState(StripeMeterFields, {
    delivery,
    memberships: [{ id: 'proj-1', name: 'Atlas', role: 'manager' }],
    sinkStripeAdvanced: false
  });

  const project = findControl(target, 'Project', HTMLSelectElement);
  const customer = findControl(target, 'Stripe customer', HTMLInputElement);
  expect(project.id).not.toBe('');
  expect(customer.id).not.toBe('');
  expect(project.hasAttribute('aria-label')).toBe(false);
  expect(customer.hasAttribute('aria-label')).toBe(false);
  expect(project.closest('.form-field')?.classList.contains('compact')).toBe(true);
  expect(customer.closest('.form-field')?.classList.contains('compact')).toBe(true);
});

it('focuses Add mapping when removing the second-to-last customer row disables the remaining remove button', async () => {
  const delivery = $state({
    type: 'stripe_meter' as const,
    streams: ['metering'] as ['metering'],
    format: 'stripe' as const,
    stripeEvent: 'olp.charge',
    stripeValue: 'cost_cents',
    stripeCustomerKey: 'olp_project',
    stripeValueKey: 'olp_value',
    customers: [
      { project: 'proj-1', customer: 'cus_123' },
      { project: 'proj-2', customer: 'cus_456' }
    ]
  });
  const { target } = mountWithState(
    StripeMeterFields,
    {
      delivery,
      memberships: [
        { id: 'proj-1', name: 'Atlas', role: 'manager' },
        { id: 'proj-2', name: 'Nova', role: 'manager' }
      ],
      sinkStripeAdvanced: false
    },
    { attach: true }
  );

  const removeButtons = Array.from(target.querySelectorAll<HTMLButtonElement>('button[data-remove-customer]'));
  expect(removeButtons).toHaveLength(2);
  removeButtons[1]!.focus();
  flushSync(() => removeButtons[1]!.click());
  await tick();

  const remainingRemove = target.querySelector<HTMLButtonElement>('button[data-remove-customer]');
  const addButton = target.querySelector<HTMLButtonElement>('button[data-add-customer]');
  expect(remainingRemove?.disabled).toBe(true);
  expect(document.activeElement).toBe(addButton);
});

it('labels each remove button with project name, customer ID, or 1-based row number', () => {
  const delivery = $state({
    type: 'stripe_meter' as const,
    streams: ['metering'] as ['metering'],
    format: 'stripe' as const,
    stripeEvent: 'olp.charge',
    stripeValue: 'cost_cents',
    stripeCustomerKey: 'olp_project',
    stripeValueKey: 'olp_value',
    customers: [
      { project: 'proj-1', customer: ' cus_123 ' },
      { project: 'proj-2', customer: '   ' },
      { project: '   ', customer: 'cus_456' },
      { project: '   ', customer: '   ' },
      { project: 'proj-3', customer: 'cus_789' },
      { project: 'proj-legacy', customer: 'cus_legacy' }
    ]
  });
  const { target } = mountWithState(StripeMeterFields, {
    delivery,
    memberships: [
      { id: 'proj-1', name: 'Atlas', role: 'manager' },
      { id: 'proj-2', name: 'Nova', role: 'manager' },
      { id: 'proj-3', name: '   ', role: 'manager' }
    ],
    sinkStripeAdvanced: false
  });

  const labels = Array.from(target.querySelectorAll<HTMLButtonElement>('button[data-remove-customer]')).map((button) =>
    button.getAttribute('aria-label')
  );
  expect(labels).toEqual([
    'Remove mapping for Atlas (cus_123)',
    'Remove mapping for Nova',
    'Remove mapping for cus_456',
    'Remove mapping 4',
    'Remove mapping for proj-3 (cus_789)',
    'Remove mapping for proj-legacy (cus_legacy)'
  ]);
});

it('updates remove button aria-labels live as row inputs change', () => {
  const delivery = $state({
    type: 'stripe_meter' as const,
    streams: ['metering'] as ['metering'],
    format: 'stripe' as const,
    stripeEvent: 'olp.charge',
    stripeValue: 'cost_cents',
    stripeCustomerKey: 'olp_project',
    stripeValueKey: 'olp_value',
    customers: [{ project: '', customer: '' }]
  });
  const { target } = mountWithState(StripeMeterFields, {
    delivery,
    memberships: [
      { id: 'proj-1', name: 'Atlas', role: 'manager' },
      { id: 'proj-2', name: 'Nova', role: 'manager' }
    ],
    sinkStripeAdvanced: false
  });

  const project = findControl(target, 'Project', HTMLSelectElement);
  const customer = findControl(target, 'Stripe customer', HTMLInputElement);
  const removeButton = target.querySelector<HTMLButtonElement>('button[data-remove-customer]')!;

  expect(removeButton.getAttribute('aria-label')).toBe('Remove mapping 1');

  flushSync(() => {
    project.value = 'proj-1';
    project.dispatchEvent(new Event('change', { bubbles: true }));
  });
  expect(removeButton.getAttribute('aria-label')).toBe('Remove mapping for Atlas');

  flushSync(() => {
    customer.value = 'cus_123';
    customer.dispatchEvent(new Event('input', { bubbles: true }));
  });
  expect(removeButton.getAttribute('aria-label')).toBe('Remove mapping for Atlas (cus_123)');

  flushSync(() => {
    project.value = 'proj-2';
    project.dispatchEvent(new Event('change', { bubbles: true }));
  });
  expect(removeButton.getAttribute('aria-label')).toBe('Remove mapping for Nova (cus_123)');

  flushSync(() => {
    customer.value = '   ';
    customer.dispatchEvent(new Event('input', { bubbles: true }));
  });
  expect(removeButton.getAttribute('aria-label')).toBe('Remove mapping for Nova');

  const addButton = target.querySelector<HTMLButtonElement>('button[data-add-customer]')!;
  flushSync(() => addButton.click());

  const removeButtons = Array.from(target.querySelectorAll<HTMLButtonElement>('button[data-remove-customer]'));
  expect(removeButtons).toHaveLength(2);
  expect(removeButtons[1]!.getAttribute('aria-label')).toBe('Remove mapping 2');

  const customerInputs = Array.from(target.querySelectorAll<HTMLInputElement>('input[placeholder="cus_…"]'));
  flushSync(() => {
    customerInputs[1]!.value = 'cus_999';
    customerInputs[1]!.dispatchEvent(new Event('input', { bubbles: true }));
  });
  expect(removeButtons[1]!.getAttribute('aria-label')).toBe('Remove mapping for cus_999');

  flushSync(() => {
    customerInputs[1]!.value = '   ';
    customerInputs[1]!.dispatchEvent(new Event('input', { bubbles: true }));
  });
  expect(removeButtons[1]!.getAttribute('aria-label')).toBe('Remove mapping 2');
});
