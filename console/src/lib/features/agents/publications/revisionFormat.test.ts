import { describe, expect, it } from 'vitest';
import { formatDate } from '#lib/format.js';
import { formatRevisionHeading, formatRevisionLabel } from './revisionFormat.js';

describe('revisionFormat', () => {
  it('formats short ID with current and label tags', () => {
    expect(
      formatRevisionHeading({
        id: 'aaaa1111-1111-4111-8111-111111111111',
        current: true,
        labels: ['production', 'staging']
      })
    ).toBe('aaaa1111 (current, production, staging)');
  });

  it('omits tag parentheses when revision is neither current nor labeled', () => {
    expect(formatRevisionHeading({ id: 'bbbb2222-2222-4222-8222-222222222222', current: false, labels: [] })).toBe(
      'bbbb2222'
    );
  });

  it('appends the formatted creation date in formatRevisionLabel', () => {
    const createdAt = '2026-12-27T08:00:00Z';
    expect(
      formatRevisionLabel({
        id: 'aaaa1111-1111-4111-8111-111111111111',
        current: true,
        labels: ['production'],
        created_at: createdAt
      })
    ).toBe(`aaaa1111 (current, production) · ${formatDate(createdAt)}`);
  });
});
