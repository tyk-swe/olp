import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import ApiKeySpendingFields from './ApiKeySpendingFields.svelte';
import { apiKey } from './test/fixtures';

it('clears selectedModel when removed from modelLimitNames and updates reset confirmation copy', () => {
  const onResetSpend = vi.fn();
  const props = $state({
    budget: apiKey().budget!,
    modelLimitNames: ['claude-sonnet-4-20250514', 'gpt-4o'],
    canReset: true,
    resetting: false,
    onResetSpend
  });

  const { target } = mountWithState(ApiKeySpendingFields, props, { attach: true });

  const select = target.querySelector<HTMLSelectElement>('select[aria-label="Reset scope"]');
  expect(select).not.toBeNull();

  // Select a per-model scope
  select!.value = 'claude-sonnet-4-20250514';
  select!.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  // Remove the selected model from modelLimitNames
  props.modelLimitNames = ['gpt-4o'];
  flushSync();

  expect(select!.value).toBe('');

  // Opening the confirmation dialog should now target all budget windows on this key
  clickButton(target, 'Reset spend');
  flushSync();

  const dialog = target.querySelector('dialog');
  expect(dialog?.textContent).toContain('all budget windows on this key');
  expect(dialog?.textContent).not.toContain('claude-sonnet-4-20250514');

  const confirmButton = findButton(dialog!, 'Reset spend');
  expect(confirmButton).toBeDefined();
  confirmButton!.click();
  flushSync();

  expect(onResetSpend).toHaveBeenCalledTimes(1);
  expect(onResetSpend).toHaveBeenCalledWith(undefined);
});

it('submits the selected model when confirming a per-model spend reset', () => {
  const onResetSpend = vi.fn();
  const props = $state({
    budget: apiKey().budget!,
    modelLimitNames: ['claude-sonnet-4-20250514'],
    canReset: true,
    resetting: false,
    onResetSpend
  });

  const { target } = mountWithState(ApiKeySpendingFields, props, { attach: true });

  const select = target.querySelector<HTMLSelectElement>('select[aria-label="Reset scope"]');
  expect(select).not.toBeNull();
  select!.value = 'claude-sonnet-4-20250514';
  select!.dispatchEvent(new Event('change', { bubbles: true }));
  flushSync();

  clickButton(target, 'Reset spend');
  flushSync();

  const dialog = target.querySelector('dialog');
  expect(dialog?.textContent).toContain('model "claude-sonnet-4-20250514"');

  const confirmButton = findButton(dialog!, 'Reset spend');
  expect(confirmButton).toBeDefined();
  confirmButton!.click();
  flushSync();

  expect(onResetSpend).toHaveBeenCalledTimes(1);
  expect(onResetSpend).toHaveBeenCalledWith('claude-sonnet-4-20250514');
});

it('shows current throttling and signed rollover without adding credit or debt twice', () => {
  const { target } = mountWithState(ApiKeySpendingFields, {
    budget: {
      ...apiKey().budget,
      enforcement_mode: 'throttle',
      enforcement_state: 'throttled',
      applied_throttle_percent: 20,
      daily: {
        accrued: '12',
        limit: '10',
        effective_limit: '12',
        rollover_adjustment: '2.00',
        window_ends_at: '2026-01-02T00:00:00Z'
      },
      total: {
        accrued: '9',
        limit: '30',
        effective_limit: '30',
        rollover_adjustment: '-4.25',
        budget_duration: '10d',
        window_ends_at: '2026-01-10T00:00:00Z'
      }
    }
  });
  expect(target.textContent).toContain('Throttled · 20%');
  expect(target.textContent).not.toContain('refused');
  expect(target.textContent).toContain('12.00 / 12.00');
  expect(target.textContent).toContain('Rollover credit 2.00');
  expect(target.textContent).toContain('Rollover debt 4.25');
  expect(target.textContent).toContain('Total (10d)');
});

it('labels a lifetime soft cap without a sentinel expiry or a refusal message', () => {
  const { target } = mountWithState(ApiKeySpendingFields, {
    budget: {
      ...apiKey().budget,
      enforcement_mode: 'soft',
      enforcement_state: 'soft_exceeded',
      total: { accrued: '51', limit: '50', budget_duration: null, window_ends_at: '2100-01-01T00:00:00Z' }
    }
  });
  expect(target.textContent).toContain('Lifetime accrued / limit');
  expect(target.textContent).toContain('Soft cap exceeded');
  expect(target.textContent).not.toMatch(/refused|2099|2100/);
});
