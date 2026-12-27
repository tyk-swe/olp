import { createRawSnippet } from 'svelte';
import { expect, it } from 'vitest';
import { findControl, mountWithState, reportedError } from '#test/mount.js';
import DateTimeField from './DateTimeField.svelte';
import FormField from './FormField.svelte';
import InputField from './InputField.svelte';
import JsonField from './JsonField.svelte';
import KeyValueField from './KeyValueField.svelte';
import SelectField from './SelectField.svelte';
import TextareaField from './TextareaField.svelte';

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

it('renders an aria-hidden required marker on FormField and forwards required via controlAttributes', () => {
  let receivedRequired: boolean | undefined;
  const control = createRawSnippet<[{ id: string; required: boolean | undefined }]>((getAttrs) => {
    receivedRequired = getAttrs().required;
    return { render: () => `<input id="${getAttrs().id}" ${getAttrs().required ? 'required' : ''} />` };
  });

  const { target } = mountWithState(FormField, {
    id: 'project-field',
    label: 'Project',
    required: true,
    control: control as never
  });

  const marker = target.querySelector<HTMLElement>('label .required-marker');
  expect(marker).not.toBeNull();
  expect(marker?.textContent).toBe('');
  expect(marker?.getAttribute('aria-hidden')).toBe('true');
  expect(target.querySelector('label')?.textContent?.trim()).toBe('Project');
  expect(receivedRequired).toBe(true);

  const input = findControl(target, 'Project', HTMLInputElement);
  expect(input.id).toBe('project-field');
  expect(input.required).toBe(true);
});

it('omits the required marker when required is false or hasControl is false', () => {
  const { target: optionalTarget } = mountWithState(InputField, { label: 'Optional note', value: '' });
  expect(optionalTarget.querySelector('.required-marker')).toBeNull();

  const readonlyValue = createRawSnippet(() => ({ render: () => '<span>Static</span>' }));
  const { target: readonlyTarget } = mountWithState(FormField, {
    label: 'Read-only field',
    required: true,
    hasControl: false,
    control: readonlyValue
  });
  expect(readonlyTarget.querySelector('.required-marker')).toBeNull();
  expect(readonlyTarget.querySelector('span.field-label')?.textContent).toBe('Read-only field');
});

it('renders aria-hidden required markers across all shared field wrappers and preserves exact label text', () => {
  const inputMount = mountWithState(InputField, { label: 'Sink name', required: true, value: '' });
  expect(inputMount.target.querySelector('label .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(inputMount.target.querySelector('label')?.textContent?.trim()).toBe('Sink name');
  expect(findControl(inputMount.target, 'Sink name', HTMLInputElement).required).toBe(true);

  const selectMount = mountWithState(SelectField, {
    label: 'Region',
    required: true,
    value: 'us',
    options: [{ value: 'us', label: 'US' }]
  });
  expect(selectMount.target.querySelector('label .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(selectMount.target.querySelector('label')?.textContent?.trim()).toBe('Region');
  expect(findControl(selectMount.target, 'Region', HTMLSelectElement).required).toBe(true);

  const textareaMount = mountWithState(TextareaField, { label: 'Prompt', required: true, value: '' });
  expect(textareaMount.target.querySelector('label .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(textareaMount.target.querySelector('label')?.textContent?.trim()).toBe('Prompt');
  expect(findControl(textareaMount.target, 'Prompt', HTMLTextAreaElement).required).toBe(true);

  const dateTimeMount = mountWithState(DateTimeField, { label: 'Starts at', required: true, value: '' });
  expect(dateTimeMount.target.querySelector('label .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(dateTimeMount.target.querySelector('label')?.textContent?.trim()).toBe('Starts at');
  expect(findControl(dateTimeMount.target, 'Starts at', HTMLInputElement).required).toBe(true);

  const jsonMount = mountWithState(JsonField, { label: 'Configuration', required: true, value: '{}' });
  expect(jsonMount.target.querySelector('label .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(jsonMount.target.querySelector('label')?.textContent?.trim()).toBe('Configuration');
  expect(findControl(jsonMount.target, 'Configuration', HTMLTextAreaElement).required).toBe(true);

  const kvMount = mountWithState(KeyValueField, { label: 'Headers', required: true, value: '' });
  expect(kvMount.target.querySelector('legend.kv-heading .required-marker[aria-hidden="true"]')).not.toBeNull();
  expect(kvMount.target.querySelector('legend.kv-heading')?.textContent?.trim()).toBe('Headers');

  const kvOptionalMount = mountWithState(KeyValueField, { label: 'Optional headers', required: false, value: '' });
  expect(kvOptionalMount.target.querySelector('legend.kv-heading .required-marker')).toBeNull();
});

it('renders inline InputField with unit suffix without duplicating label and composes external aria-describedby', () => {
  const { target } = mountWithState(InputField, {
    id: 'retention-days',
    label: 'Keep usage details for',
    inline: true,
    unit: 'days',
    unitLabel: 'days',
    externalErrorId: 'retention-days-error',
    'aria-describedby': 'retention-days-help',
    value: '30'
  });

  expect(target.querySelector('label')).toBeNull();
  expect(target.querySelector('.form-field')).toBeNull();

  const input = target.querySelector<HTMLInputElement>('#retention-days');
  const unit = target.querySelector<HTMLElement>('.form-field-control.has-unit .form-field-unit');
  const unitDescription = target.querySelector<HTMLElement>('#retention-days-unit');

  expect(input).not.toBeNull();
  expect(input?.getAttribute('aria-label')).toBe('Keep usage details for');
  expect(input?.getAttribute('aria-invalid')).toBe('true');
  expect(unit?.textContent).toBe('days');
  expect(unitDescription?.textContent).toBe('days');
  expect(input?.getAttribute('aria-describedby')?.split(' ')).toEqual([
    'retention-days-error',
    'retention-days-help',
    'retention-days-unit'
  ]);
});

it('forwards optional bindable inputEl ref and supports inline aria-label override on InputField', () => {
  const state = $state<{ value: string; inputEl: HTMLInputElement | undefined }>({ value: '', inputEl: undefined });
  const { target } = mountWithState(InputField, {
    label: 'Search models',
    type: 'search',
    inline: true,
    get value() {
      return state.value;
    },
    set value(next: string) {
      state.value = next;
    },
    get inputEl() {
      return state.inputEl;
    },
    set inputEl(next: HTMLInputElement | undefined) {
      state.inputEl = next;
    }
  });

  expect(target.querySelector('label')).toBeNull();
  expect(target.querySelector('.form-field')).toBeNull();
  const input = target.querySelector<HTMLInputElement>('input[type="search"]');
  expect(input).not.toBeNull();
  expect(state.inputEl).toBe(input);
  expect(input?.getAttribute('aria-label')).toBe('Search models');

  const override = mountWithState(InputField, {
    label: 'Search models',
    'aria-label': 'Filter model inventory',
    type: 'search',
    inline: true,
    value: ''
  });
  expect(override.target.querySelector('input')?.getAttribute('aria-label')).toBe('Filter model inventory');
});
