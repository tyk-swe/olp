import { describe, expect, it } from 'vitest';
import { errorBadgeLabel, HISTORY_POLL_OPTIONS, normalizePollInterval } from './historyListHelpers.js';

describe('historyListHelpers', () => {
  it('exposes the Off, 10s, and 30s polling options', () => {
    expect(HISTORY_POLL_OPTIONS).toEqual([
      { value: false, label: 'Off' },
      { value: 10_000, label: '10s' },
      { value: 30_000, label: '30s' }
    ]);
  });

  it('normalizes supported poll intervals and falls back to false for unsupported values', () => {
    expect(normalizePollInterval(false)).toBe(false);
    expect(normalizePollInterval(10_000)).toBe(10_000);
    expect(normalizePollInterval(30_000)).toBe(30_000);
    expect(normalizePollInterval(0)).toBe(false);
    expect(normalizePollInterval(5_000)).toBe(false);
    expect(normalizePollInterval(60_000)).toBe(false);
  });

  it('formats singular and plural error badge labels', () => {
    expect(errorBadgeLabel(1)).toBe('1 error');
    expect(errorBadgeLabel(0)).toBe('0 errors');
    expect(errorBadgeLabel(2)).toBe('2 errors');
    expect(errorBadgeLabel(1_250)).toBe('1,250 errors');
  });
});
