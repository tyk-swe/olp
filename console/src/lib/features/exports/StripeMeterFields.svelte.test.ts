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
