import { expect, it, vi } from 'vitest';
import { clickButton, findControl, mountWithState } from '#test/mount.js';
import CalculatorUsageFields from './CalculatorUsageFields.svelte';
import { emptyCalculatorForm } from './calculatorUsage.js';

it('associates visible compact labels with dynamic tool call inputs', () => {
  const form = $state(emptyCalculatorForm());
  const { target } = mountWithState(CalculatorUsageFields, {
    form,
    providers: [],
    projects: [],
    busy: false,
    onSubmit: vi.fn()
  });

  target.querySelector('summary')!.click();
  clickButton(target, 'Add tool call');

  const toolName = findControl(target, 'Tool name', HTMLInputElement);
  const calls = findControl(target, 'Calls', HTMLInputElement);
  expect(toolName.id).not.toBe('');
  expect(calls.id).not.toBe('');
  expect(toolName.hasAttribute('aria-label')).toBe(false);
  expect(calls.hasAttribute('aria-label')).toBe(false);
  expect(calls.getAttribute('placeholder')).toBeNull();
  expect(toolName.closest('.form-field')?.classList.contains('compact')).toBe(true);
  expect(calls.closest('.form-field')?.classList.contains('compact')).toBe(true);
});
