import { describe, expect, it } from 'vitest';
import {
  definitionTemplate,
  mergeGuardrailConfig,
  readGuardrailConfig,
  readRegexRules,
  readStringList
} from './definitionDraft.js';

describe('guardrail definitionDraft helpers', () => {
  it('provides valid JSON starter templates for built-in and external types', () => {
    const types = [
      'builtin.keywords',
      'builtin.regex',
      'builtin.pii',
      'builtin.secrets',
      'builtin.tools',
      'model',
      'plugin'
    ] as const;

    for (const type of types) {
      const parsed = JSON.parse(definitionTemplate(type));
      expect(typeof parsed).toBe('object');
      expect(Array.isArray(parsed)).toBe(false);
    }
  });

  it('preserves unknown properties when merging structured edits into JSON', () => {
    const raw = JSON.stringify({
      words: ['confidential'],
      substrings: false,
      custom_flag: true,
      nested: { weight: 2 }
    });

    const merged = mergeGuardrailConfig(raw, {
      words: ['confidential', 'internal-only'],
      substrings: true,
      replacement: '[REDACTED]'
    });

    expect(JSON.parse(merged)).toEqual({
      words: ['confidential', 'internal-only'],
      substrings: true,
      replacement: '[REDACTED]',
      custom_flag: true,
      nested: { weight: 2 }
    });
  });

  it('deletes keys when patch sets them to undefined without touching unknown keys', () => {
    const raw = JSON.stringify({ words: ['a'], replacement: '[X]', extra: 'keep' });
    const merged = mergeGuardrailConfig(raw, { replacement: undefined });
    expect(JSON.parse(merged)).toEqual({ words: ['a'], extra: 'keep' });
  });

  it('reads string lists and regex rules safely', () => {
    const config = readGuardrailConfig(
      JSON.stringify({
        words: ['one', 2, 'two'],
        rules: [
          { id: 'r1', pattern: '\\d+', replacement: '[NUM]' },
          { id: 'r2', pattern: 'foo' }
        ]
      })
    );
    expect(config).not.toBeNull();
    expect(readStringList(config, 'words')).toEqual(['one', 'two']);
    expect(readRegexRules(config)).toEqual([
      { id: 'r1', pattern: '\\d+', replacement: '[NUM]' },
      { id: 'r2', pattern: 'foo' }
    ]);
  });
});
