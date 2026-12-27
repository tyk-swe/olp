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
