import { expect, it } from 'vitest';
import { findControl, mountWithState, reportedError } from '#test/mount.js';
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
