import { describe, expect, it } from 'vitest';
import {
  attributionRowsProblem,
  MAX_ATTRIBUTION_FILTERS,
  parseAttributionParam,
  readAttributionRows,
  rowsToAttributionParams
} from './attributionFilter.js';

describe('multi-tag attribution filter helpers', () => {
  it('parses key=value and key-only entries and preserves equals in values', () => {
    expect(parseAttributionParam('team=core')).toEqual({ key: 'team', value: 'core' });
    expect(parseAttributionParam('expr=a=b')).toEqual({ key: 'expr', value: 'a=b' });
    expect(parseAttributionParam('tier')).toEqual({ key: 'tier', value: '' });
  });

  it('reads repeated attribution params and merges legacy attribution_key/value without duplicates', () => {
    const params = new URLSearchParams();
    params.append('attribution', 'team=core');
    params.append('attribution', 'env=prod');
    params.set('attribution_key', 'team');
    params.set('attribution_value', 'core');

    expect(readAttributionRows(params)).toEqual([
      { key: 'team', value: 'core' },
      { key: 'env', value: 'prod' }
    ]);
    expect(
      rowsToAttributionParams([
        { key: 'team', value: 'core' },
        { key: 'tier', value: '' }
      ])
    ).toEqual(['team=core', 'tier']);
  });

  it('validates keys, values, max count, and session_id compatibility', () => {
    expect(
      attributionRowsProblem(
        [
          { key: 'team', value: 'core' },
          { key: 'env', value: 'prod' }
        ],
        'any',
        'sess-1'
      )
    ).toBeNull();

    expect(attributionRowsProblem([{ key: '', value: 'core' }])).toBe(
      'An attribution value needs its attribution key.'
    );
    expect(attributionRowsProblem([{ key: 'bad key!', value: 'core' }])).toContain('Invalid attribution key');
    expect(attributionRowsProblem([{ key: 'session', value: 'sess-2' }], 'all', 'sess-1')).toBe(
      'The session filter conflicts with the session attribution value.'
    );

    const tooMany = Array.from({ length: MAX_ATTRIBUTION_FILTERS + 1 }, (_, i) => ({ key: `k${i}`, value: 'v' }));
    expect(attributionRowsProblem(tooMany)).toContain(`at most ${MAX_ATTRIBUTION_FILTERS}`);
  });
});
