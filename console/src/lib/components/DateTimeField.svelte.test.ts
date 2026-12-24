import { expect, it } from 'vitest';
import { localTimeZoneName } from '#lib/format.js';
import { findControl, mountWithState, reportedError } from '#test/mount.js';
import DateTimeField from './DateTimeField.svelte';

it('renders the local timezone hint on datetime-local inputs and links it via aria-describedby', () => {
  const { target } = mountWithState(DateTimeField, { label: 'Effective at', value: '' });

  const input = findControl(target, 'Effective at', HTMLInputElement);
  const hint = target.querySelector<HTMLElement>('small');
  const tz = localTimeZoneName();

  expect(input.type).toBe('datetime-local');
  expect(hint?.textContent).toBe(`Local time (${tz}).`);
  expect(input.getAttribute('aria-describedby')).toBe(hint?.id);
});

it('merges an existing hint with the local timezone cue and links errors', () => {
  const { target } = mountWithState(
    DateTimeField,
    { label: 'Earlier expiry (optional)', hint: 'Blank = window end.', error: 'Choose a future time.', value: '' },
    { attach: true }
  );

  const input = findControl(target, 'Earlier expiry (optional)', HTMLInputElement);
  const hint = target.querySelector<HTMLElement>('small');
  const tz = localTimeZoneName();

  expect(hint?.textContent).toBe(`Local time (${tz}). Blank = window end.`);
  expect(reportedError(input)).toBe('Choose a future time.');
  expect(input.getAttribute('aria-describedby')).toContain(hint?.id ?? '');
});

it('omits the local timezone prefix when falling back to a text input', () => {
  const { target } = mountWithState(DateTimeField, { label: 'From', type: 'text', value: '2026-01-01T00:00:00Z' });

  const input = findControl(target, 'From', HTMLInputElement);
  expect(input.type).toBe('text');
  expect(target.querySelector('small')).toBeNull();
});
