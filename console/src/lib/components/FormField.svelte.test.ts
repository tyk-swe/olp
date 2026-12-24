import { expect, it } from 'vitest';
import { mountWithState, findControl } from '#test/mount.js';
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
