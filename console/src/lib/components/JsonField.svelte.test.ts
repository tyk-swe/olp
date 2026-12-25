import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { clickButton, findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import JsonField from './JsonField.svelte';

describe('JsonField', () => {
  it('validates JSON syntax and expected root type on blur and live input', () => {
    const { target } = mountWithState(
      JsonField,
      { label: 'Configuration (JSON)', value: '', rootType: 'object', template: '{\n  "words": []\n}' },
      { attach: true }
    );
    const textarea = findControl(target, 'Configuration (JSON)', HTMLTextAreaElement);
    expect(reportedError(textarea)).toBeUndefined();

    setFieldValue(textarea, '{');
    textarea.dispatchEvent(new Event('blur'));
    flushSync();
    expect(reportedError(textarea)).toBeTruthy();

    setFieldValue(textarea, '["not-an-object"]');
    expect(reportedError(textarea)).toBe('Enter a JSON object.');

    setFieldValue(textarea, '{"ok":true}');
    expect(reportedError(textarea)).toBeUndefined();
  });

  it('validates expected array root type', () => {
    const { target } = mountWithState(
      JsonField,
      { label: 'Items (JSON)', value: '{"a":1}', rootType: 'array' },
      { attach: true }
    );
    const textarea = findControl(target, 'Items (JSON)', HTMLTextAreaElement);
    textarea.dispatchEvent(new Event('blur'));
    flushSync();
    expect(reportedError(textarea)).toBe('Enter a JSON array.');

    setFieldValue(textarea, '[{"a":1}]');
    expect(reportedError(textarea)).toBeUndefined();
  });

  it('formats valid JSON with 2-space indentation and inserts starter example when empty', () => {
    const template = '{\n  "words": [\n    "secret"\n  ]\n}';
    const { target } = mountWithState(
      JsonField,
      { label: 'Config', value: '', rootType: 'object', template },
      { attach: true }
    );
    const textarea = findControl(target, 'Config', HTMLTextAreaElement);

    expect(findButton(target, 'Insert example')).toBeDefined();
    clickButton(target, 'Insert example');
    expect(textarea.value).toBe(template);
    expect(findButton(target, 'Insert example')).toBeUndefined();

    setFieldValue(textarea, '{"a":1,"b":[2,3]}');
    clickButton(target, 'Format');
    expect(textarea.value).toBe('{\n  "a": 1,\n  "b": [\n    2,\n    3\n  ]\n}');
  });

  it('prefers an explicit external error over live validation', () => {
    const { target } = mountWithState(
      JsonField,
      { label: 'Secret JSON', value: '{}', rootType: 'object', error: 'Server rejected this value.' },
      { attach: true }
    );
    const textarea = findControl(target, 'Secret JSON', HTMLTextAreaElement);
    expect(reportedError(textarea)).toBe('Server rejected this value.');
  });

  it('moves focus to the textarea when Insert example unmounts', async () => {
    const template = '{\n  "words": ["secret"]\n}';
    const { target } = mountWithState(
      JsonField,
      { label: 'Template JSON', value: '', rootType: 'object', template },
      { attach: true }
    );
    const textarea = findControl(target, 'Template JSON', HTMLTextAreaElement);
    const insertButton = findButton(target, 'Insert example')!;
    insertButton.focus();
    expect(document.activeElement).toBe(insertButton);

    insertButton.click();
    flushSync();
    await Promise.resolve();

    expect(findButton(target, 'Insert example')).toBeUndefined();
    expect(document.activeElement).toBe(textarea);
  });
});
