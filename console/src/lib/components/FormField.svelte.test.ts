import { createRawSnippet } from 'svelte';
import { expect, it } from 'vitest';
import { findControl, mountWithState, reportedError } from '#test/mount.js';
import FormField from './FormField.svelte';
import InputField from './InputField.svelte';

it('renders FormField errors with role=alert and links control via aria-describedby', () => {
  const { target } = mountWithState(InputField, {
    label: 'Pool name',
    hint: 'Used in routing.',
    error: 'Enter a pool name.',
    value: ''
  });

  const input = findControl(target, 'Pool name', HTMLInputElement);
  const error = target.querySelector<HTMLElement>('.field-error[role="alert"]');
  const hint = target.querySelector<HTMLElement>('small');

  expect(error?.textContent).toBe('Enter a pool name.');
  expect(error?.id).toBeTruthy();
  expect(input.getAttribute('aria-invalid')).toBe('true');
  expect(input.getAttribute('aria-describedby')?.split(' ')).toEqual([error?.id, hint?.id]);
});

it('renders a compact FormField with linked label, hint, and error attributes', () => {
  const { target } = mountWithState(
    InputField,
    {
      label: 'Alias name',
      compact: true,
      hint: 'Used in client requests.',
      error: 'Alias name is required.',
      value: ''
    },
    { attach: true }
  );

  const wrapper = target.querySelector('.form-field');
  expect(wrapper?.classList.contains('compact')).toBe(true);

  const input = findControl(target, 'Alias name', HTMLInputElement);
  const label = target.querySelector('label');
  expect(label?.getAttribute('for')).toBe(input.id);
  expect(reportedError(input)).toBe('Alias name is required.');
  expect(input.getAttribute('aria-describedby')).toContain(`${input.id}-hint`);
});

it('renders a non-control field-label span instead of label when hasControl is false', () => {
  const readonlyValue = createRawSnippet(() => ({ render: () => '<span class="readonly-value">80%</span>' }));
  const { target } = mountWithState(FormField, {
    id: 'threshold-readonly',
    label: 'Threshold',
    compact: true,
    hasControl: false,
    unit: '%',
    control: readonlyValue
  });

  expect(target.querySelector('label')).toBeNull();
  const fieldLabel = target.querySelector<HTMLElement>('.form-field.compact > span.field-label');
  expect(fieldLabel?.textContent).toBe('Threshold');
  expect(target.querySelector('.form-field-unit')).toBeNull();
  expect(target.querySelector('.readonly-value')?.textContent).toBe('80%');
});

it('exposes unit suffix without aria-hidden and composes aria-describedby with error, externalErrorId, and hint', () => {
  const { target } = mountWithState(InputField, {
    id: 'budget-threshold',
    label: 'Threshold',
    unit: '%',
    unitLabel: 'percent',
    hint: 'Percentage of cap.',
    error: 'Must be between 1 and 100.',
    externalErrorId: 'row-error-1',
    value: '80'
  });

  const input = findControl(target, 'Threshold', HTMLInputElement);
  const unit = target.querySelector<HTMLElement>('.form-field-unit');
  const unitDescription = target.querySelector<HTMLElement>('#budget-threshold-unit');
  const error = target.querySelector<HTMLElement>('.field-error[role="alert"]');
  const hint = target.querySelector<HTMLElement>('small');

  expect(unit).not.toBeNull();
  expect(unit?.textContent).toBe('%');
  expect(unit?.getAttribute('aria-hidden')).toBeNull();
  expect(unitDescription?.textContent).toBe('percent');
  expect(input.getAttribute('aria-invalid')).toBe('true');
  expect(input.getAttribute('aria-describedby')?.split(' ')).toEqual([
    error?.id,
    'row-error-1',
    hint?.id,
    unitDescription?.id
  ]);
});

it('links the visible unit element directly via aria-describedby when unitLabel is omitted', () => {
  const { target } = mountWithState(InputField, { id: 'rate-limit', label: 'Limit', unit: 'rpm', value: '60' });

  const input = findControl(target, 'Limit', HTMLInputElement);
  const unit = target.querySelector<HTMLElement>('.form-field-unit');

  expect(unit?.id).toBe('rate-limit-unit');
  expect(unit?.textContent).toBe('rpm');
  expect(unit?.getAttribute('aria-hidden')).toBeNull();
  expect(input.getAttribute('aria-describedby')).toBe('rate-limit-unit');
});
