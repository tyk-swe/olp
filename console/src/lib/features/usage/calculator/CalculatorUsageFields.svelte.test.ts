import { expect, it, vi } from 'vitest';
import { assertInvalidFieldLinkage, assertUniqueActionNames } from '#test/a11y.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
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

it('gives each repeated tool call Remove button a unique accessible name preserving its visible label', () => {
  const form = $state(emptyCalculatorForm());
  const { target } = mountWithState(
    CalculatorUsageFields,
    { form, providers: [], projects: [], busy: false, onSubmit: vi.fn() },
    { attach: true }
  );

  target.querySelector('summary')!.click();
  clickButton(target, 'Add tool call');
  clickButton(target, 'Add tool call');

  const removeButtons = target.querySelectorAll<HTMLButtonElement>('[data-remove-tool-call]');
  expect(removeButtons).toHaveLength(2);
  expect(assertUniqueActionNames(removeButtons)).toEqual(['Remove tool call 1', 'Remove tool call 2']);

  const toolNameInputs = [
    ...target.querySelectorAll<HTMLInputElement>('.tool-call-row input[placeholder="Tool name"]')
  ];
  setFieldValue(toolNameInputs[0], 'web_search');
  expect(assertUniqueActionNames(target.querySelectorAll('[data-remove-tool-call]'))).toEqual([
    'Remove tool call web_search',
    'Remove tool call 2'
  ]);
});

it('links per-field errors and cross-field tokenShares errors via aria-invalid and aria-describedby', () => {
  const form = $state({ ...emptyCalculatorForm(), toolCalls: [{ name: 'web_search', count: '0' }] });
  const { target } = mountWithState(
    CalculatorUsageFields,
    {
      form,
      providers: [],
      projects: [],
      errors: {
        providerId: 'Choose a provider.',
        model: 'Enter a model name.',
        input_tokens: 'Input tokens must be a non-negative whole number.',
        startedAt: 'Started at must be a valid date and time.',
        'toolCalls.0.count': 'Tool calls must be a positive whole number.',
        tokenShares: 'Token shares must fit inside the input and output totals.'
      },
      busy: false,
      onSubmit: vi.fn()
    },
    { attach: true }
  );

  assertInvalidFieldLinkage(findControl(target, 'Provider', HTMLSelectElement), 'Choose a provider.');
  assertInvalidFieldLinkage(findControl(target, 'Model', HTMLInputElement), 'Enter a model name.');
  assertInvalidFieldLinkage(
    findControl(target, 'Started at', HTMLInputElement),
    'Started at must be a valid date and time.'
  );
  assertInvalidFieldLinkage(
    findControl(target, 'Input tokens', HTMLInputElement),
    'Input tokens must be a non-negative whole number.'
  );
  assertInvalidFieldLinkage(
    findControl(target, 'Output tokens', HTMLInputElement),
    'Token shares must fit inside the input and output totals.'
  );
  assertInvalidFieldLinkage(
    findControl(target, 'Calls', HTMLInputElement),
    'Tool calls must be a positive whole number.'
  );
});
