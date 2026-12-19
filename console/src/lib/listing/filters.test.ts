import { describe, expect, it } from 'vitest';
import { rangeProblem, timeOrder, timeValid } from './filters';

describe('time filters', () => {
  it.each([
    '2024-02-29T23:59',
    '2000-02-29T00:00',
    '2025-01-01T12:00Z',
    '2025-01-01 12:00:00Z',
    '2025-01-01 12:00',
    '2025-01-31T12:30:45Z',
    '2025-01-31T12:30:45.123456789+05:30'
  ])('accepts a real calendar time %s', (value) => {
    expect(timeValid(value)).toBe(true);
  });

  it.each([
    '2023-02-29T12:00',
    '1900-02-29T12:00',
    '2024-02-30T12:00',
    '2025-04-31T12:00',
    '2025-01-01T24:00',
    '2025-01-01T12:60',
    'not-a-time'
  ])('rejects an invalid calendar time %s', (value) => {
    expect(timeValid(value)).toBe(false);
  });

  it('compares fractional seconds without rounding away nanoseconds', () => {
    const earlier = '2025-01-31T12:30:00.123456789Z';
    const later = '2025-01-31T12:30:00.123456790Z';
    const equivalent = '2025-01-31T07:30:00.123456789-05:00';

    expect(timeOrder(earlier)).toBe(timeOrder(equivalent));
    expect(timeOrder(earlier) < timeOrder(later)).toBe(true);
    expect(rangeProblem(earlier, later, 'Invalid range')).toBeNull();
    expect(rangeProblem(later, earlier, 'Invalid range')).toBe('Invalid range');
    expect(rangeProblem(earlier, earlier, 'Invalid range')).toBe('Invalid range');
    expect(rangeProblem(undefined, earlier, 'Invalid range')).toBeNull();
  });
});
