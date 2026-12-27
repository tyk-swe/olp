import { describe, expect, it } from 'vitest';
import { formatDate } from '#lib/format.js';
import { formatRevisionOptionLabel, formatRevisionTitle } from './revisionLabel.js';

describe('revisionLabel', () => {
  it('formats short ID with current and label tags', () => {
    expect(
      formatRevisionTitle({
        id: 'aaaa1111-1111-4111-8111-111111111111',
        current: true,
        labels: ['production', 'staging']
      })
    ).toBe('aaaa1111 (current, production, staging)');
  });

  it('formats short ID without parentheses when there are no tags', () => {
    expect(formatRevisionTitle({ id: 'bbbb2222-2222-4222-8222-222222222222', current: false, labels: [] })).toBe(
      'bbbb2222'
    );
  });

  it('appends the formatted creation date for select options', () => {
    const createdAt = '2026-12-27T08:00:00Z';
    expect(
      formatRevisionOptionLabel({
        id: 'aaaa1111-1111-4111-8111-111111111111',
        current: true,
        labels: ['production'],
        created_at: createdAt
      })
    ).toBe(`aaaa1111 (current, production) · ${formatDate(createdAt)}`);
  });
});
