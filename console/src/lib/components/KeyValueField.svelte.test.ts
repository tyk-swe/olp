import { tick } from 'svelte';
import { describe, expect, it } from 'vitest';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import KeyValueField from './KeyValueField.svelte';

describe('KeyValueField', () => {
  it('adds, edits, and removes string key-value rows while syncing JSON and preserving unknown keys', () => {
    const { target } = mountWithState(
      KeyValueField,
      {
        label: 'Credentials',
        jsonLabel: 'Credential JSON',
        value: JSON.stringify({ api_key: 'initial', nested: { keep: true }, count: 3 })
      },
      { attach: true }
    );
    const textarea = findControl(target, 'Credential JSON', HTMLTextAreaElement);
    const inputs = () => [...target.querySelectorAll<HTMLInputElement>('input')];

    expect(inputs().map((el) => el.value)).toEqual(['api_key', 'initial']);
    expect(target.textContent).toContain('Additional non-string JSON properties are preserved in Edit as JSON.');

    setFieldValue(inputs()[1], 'updated');
    expect(JSON.parse(textarea.value)).toEqual({ api_key: 'updated', nested: { keep: true }, count: 3 });

    clickButton(target, 'Add field');
    const allInputs = inputs();
    setFieldValue(allInputs[2], 'region');
    setFieldValue(allInputs[3], 'us-east-1');
    expect(JSON.parse(textarea.value)).toEqual({
      api_key: 'updated',
      region: 'us-east-1',
      nested: { keep: true },
      count: 3
    });

    clickButton(target, 'Remove');
    expect(JSON.parse(textarea.value)).toEqual({ region: 'us-east-1', nested: { keep: true }, count: 3 });
  });

  it('masks secret values and toggles visibility when secret mode is enabled', () => {
    const { target } = mountWithState(
      KeyValueField,
      {
        label: 'Secret fields',
        jsonLabel: 'Secret fields as JSON',
        value: JSON.stringify({ api_key: 'top-secret' }),
        secret: true
      },
      { attach: true }
    );
    const valueInput = () => target.querySelectorAll<HTMLInputElement>('input')[1];
    expect(valueInput().type).toBe('password');

    clickButton(target, 'Show');
    expect(valueInput().type).toBe('text');

    clickButton(target, 'Hide');
    expect(valueInput().type).toBe('password');
  });

  it('syncs rows when raw JSON is edited directly', () => {
    const { target } = mountWithState(
      KeyValueField,
      { label: 'Headers', jsonLabel: 'Headers JSON', value: '{}' },
      { attach: true }
    );
    const textarea = findControl(target, 'Headers JSON', HTMLTextAreaElement);
    setFieldValue(textarea, '{"authorization":"Bearer token"}');

    const inputs = [...target.querySelectorAll<HTMLInputElement>('input')];
    expect(inputs.map((el) => el.value)).toEqual(['authorization', 'Bearer token']);
  });

  it('renders visible compact FormField labels with zero sr-only elements', () => {
    const { target } = mountWithState(
      KeyValueField,
      {
        label: 'Secret fields',
        jsonLabel: 'Secret fields as JSON',
        value: JSON.stringify({ api_key: 'top-secret', region: 'us-east-1' }),
        secret: true
      },
      { attach: true }
    );

    expect(target.querySelectorAll('.sr-only')).toHaveLength(0);

    const compactFields = [...target.querySelectorAll('.form-field.compact')];
    expect(compactFields).toHaveLength(4);
    expect(compactFields.map((field) => field.querySelector('label')?.textContent?.trim())).toEqual([
      'Field 1 key',
      'Field 1 value',
      'Field 2 key',
      'Field 2 value'
    ]);

    expect(findControl(target, 'Field 1 key').value).toBe('api_key');
    expect(findControl(target, 'Field 1 value').value).toBe('top-secret');
    expect(findControl(target, 'Field 2 key').value).toBe('region');
    expect(findControl(target, 'Field 2 value').value).toBe('us-east-1');
  });

  it('generates unique id and for pairs across two simultaneously mounted instances', () => {
    const first = mountWithState(
      KeyValueField,
      { label: 'Primary credentials', value: JSON.stringify({ api_key: 'one' }) },
      { attach: true }
    );
    const second = mountWithState(
      KeyValueField,
      { label: 'Fallback credentials', value: JSON.stringify({ api_key: 'two' }) },
      { attach: true }
    );

    const firstInputs = [...first.target.querySelectorAll<HTMLInputElement>('.kv-row input')];
    const secondInputs = [...second.target.querySelectorAll<HTMLInputElement>('.kv-row input')];
    const allIds = [...firstInputs, ...secondInputs].map((input) => input.id);

    expect(allIds).toHaveLength(4);
    expect(new Set(allIds).size).toBe(4);

    for (const root of [first.target, second.target]) {
      const labels = [...root.querySelectorAll<HTMLLabelElement>('.kv-row label')];
      expect(labels).toHaveLength(2);
      for (const label of labels) {
        const htmlFor = label.getAttribute('for');
        expect(htmlFor).toBeTruthy();
        expect(document.querySelectorAll(`[id="${htmlFor}"]`)).toHaveLength(1);
        expect(label.control).toBe(document.getElementById(htmlFor!));
      }
    }

    expect(findControl(first.target, 'Field 1 value').value).toBe('one');
    expect(findControl(second.target, 'Field 1 value').value).toBe('two');
  });

  it('moves focus to the next row, previous row, or Add field button after row removal', async () => {
    const { target } = mountWithState(
      KeyValueField,
      { label: 'Headers', value: JSON.stringify({ first: '1', second: '2', third: '3' }) },
      { attach: true }
    );

    const removeButtons = () =>
      [...target.querySelectorAll<HTMLButtonElement>('.kv-row button')].filter(
        (button) => button.textContent?.trim() === 'Remove'
      );

    // Removing the first row focuses the next row's key input ("second").
    removeButtons()[0].click();
    await tick();
    expect(document.activeElement).toBe(findControl(target, 'Field 1 key'));
    expect((document.activeElement as HTMLInputElement).value).toBe('second');

    // Removing the last row ("third") focuses the previous row's key input ("second").
    removeButtons()[1].click();
    await tick();
    expect(document.activeElement).toBe(findControl(target, 'Field 1 key'));
    expect((document.activeElement as HTMLInputElement).value).toBe('second');

    // Removing the only remaining row focuses the "Add field" button.
    removeButtons()[0].click();
    await tick();
    expect(document.activeElement).toBe(findButton(target, 'Add field'));
  });
});
