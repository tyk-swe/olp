import { describe, expect, it } from 'vitest';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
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
});
