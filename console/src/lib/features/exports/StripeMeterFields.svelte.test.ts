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
