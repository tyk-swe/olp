import { describe, expect, it } from 'vitest';
import { formatAge } from './staleness';

describe('checkpoint age', () => {
  it.each([
    [null, 'Not reported'],
    [0, '0s ago'],
    [59, '59s ago'],
    [60, '1m 0s ago'],
    [3_599, '59m 59s ago'],
    [3_600, '1h 0m ago'],
    [86_399, '23h 59m ago'],
    [86_400, '1d 0h ago']
  ])('formats age %s as %s', (seconds, expected) => {
    expect(formatAge(seconds)).toBe(expected);
  });
});
