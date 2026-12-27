import { describe, expect, it } from 'vitest';
import { emptyCalculatorForm, quoteRequest } from './calculatorUsage.js';

describe('quoteRequest', () => {
  const validForm = () => ({ ...emptyCalculatorForm(), providerId: 'prov-1', model: 'gpt-4o' });

  it('omits started_at when startedAt is blank or whitespace', () => {
    const empty = quoteRequest(validForm());
    expect(empty.ok).toBe(true);
    if (empty.ok) expect(empty.value.started_at).toBeUndefined();

    const blank = quoteRequest({ ...validForm(), startedAt: '   ' });
    expect(blank.ok).toBe(true);
    if (blank.ok) expect(blank.value.started_at).toBeUndefined();
  });

  it('converts a valid startedAt timestamp to ISO-8601', () => {
    const result = quoteRequest({ ...validForm(), startedAt: '2026-10-01T12:30:00Z' });
    expect(result.ok).toBe(true);
    if (result.ok) expect(result.value.started_at).toBe('2026-10-01T12:30:00.000Z');
  });

  it.each(['not-a-date', '2026-99-99', 'invalid'])(
    'returns a form problem instead of throwing on invalid startedAt %j',
    (startedAt) => {
      const result = quoteRequest({ ...validForm(), startedAt });
      expect(result.ok).toBe(false);
      if (!result.ok) {
        expect(result.formError).toBe('Started at must be a valid date and time.');
      }
    }
  );
});
