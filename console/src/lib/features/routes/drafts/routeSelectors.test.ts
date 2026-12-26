import { describe, expect, it } from 'vitest';
import { readSelectorRows, serializeSelectorRows } from './routeSelectors.js';

describe('routeSelectors helpers', () => {
  it('parses and serializes structured request selectors while preserving unknown root and when properties', () => {
    const raw = JSON.stringify([
      {
        id: 'short',
        when: { max_input_tokens: 2000, streaming: true, custom_predicate: 'v2' },
        tags: ['small', 'fast'],
        priority: 5
      }
    ]);

    const rows = readSelectorRows(raw);
    expect(rows).not.toBeNull();
    expect(rows).toHaveLength(1);
    expect(rows![0]).toEqual({
      id: 'short',
      route: '',
      tags: 'small, fast',
      minInputTokens: '',
      maxInputTokens: '2000',
      streaming: 'true',
      tools: '',
      structuredOutput: '',
      attribution: [],
      extraWhen: { custom_predicate: 'v2' },
      extraRoot: { priority: 5 }
    });

    const updated = serializeSelectorRows([{ ...rows![0], maxInputTokens: '4000', tools: 'false' }]);

    expect(JSON.parse(updated)).toEqual([
      {
        priority: 5,
        id: 'short',
        when: { custom_predicate: 'v2', max_input_tokens: 4000, streaming: true, tools: false },
        tags: ['small', 'fast']
      }
    ]);
  });

  it('round-trips attribution predicates and omits empty attribution entries', () => {
    const raw = JSON.stringify([
      { id: 'enterprise_eu', when: { attribution: { tier: ['enterprise', 'pro'], env: ['eu'] } }, tags: ['premium'] }
    ]);

    const rows = readSelectorRows(raw);
    expect(rows).not.toBeNull();
    expect(rows![0].attribution).toEqual([
      { key: 'tier', values: 'enterprise, pro' },
      { key: 'env', values: 'eu' }
    ]);

    const edited = serializeSelectorRows([
      {
        ...rows![0],
        attribution: [
          { key: 'tier', values: 'enterprise' },
          { key: '', values: 'ignored' },
          { key: 'empty_values', values: ' , ' }
        ]
      }
    ]);
    expect(JSON.parse(edited)).toEqual([
      { id: 'enterprise_eu', when: { attribution: { tier: ['enterprise'] } }, tags: ['premium'] }
    ]);

    const cleared = serializeSelectorRows([{ ...rows![0], attribution: [] }]);
    expect(JSON.parse(cleared)).toEqual([{ id: 'enterprise_eu', when: {}, tags: ['premium'] }]);
  });

  it('preserves literal label values when another selector field changes', () => {
    const attribution = { ['__proto__']: ['red, blue'], team: [' support ', 'sales'] };
    const rows = readSelectorRows(JSON.stringify([{ id: 'team', when: { attribution }, tags: ['small'] }]));
    const updated = serializeSelectorRows([{ ...rows![0], tags: 'large' }]);
    expect(JSON.parse(updated)).toEqual([{ id: 'team', when: { attribution }, tags: ['large'] }]);
  });

  it('handles empty text and returns null for non-array JSON', () => {
    expect(readSelectorRows('')).toEqual([]);
    expect(readSelectorRows('{}')).toBeNull();
  });
});
