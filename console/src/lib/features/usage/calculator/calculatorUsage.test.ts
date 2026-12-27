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
    'returns a keyed startedAt fieldError instead of throwing on invalid startedAt %j',
    (startedAt) => {
      const result = quoteRequest({ ...validForm(), startedAt });
      expect(result.ok).toBe(false);
      if (!result.ok) {
        expect(result.fieldErrors.startedAt).toBe('Started at must be a valid date and time.');
      }
    }
  );

  it('returns keyed fieldErrors for missing providerId, model, invalid tokens, tool call counts, and token shares', () => {
    const missing = quoteRequest(emptyCalculatorForm());
    expect(missing.ok).toBe(false);
    if (!missing.ok) {
      expect(missing.fieldErrors.providerId).toBe('Choose a provider.');
      expect(missing.fieldErrors.model).toBe('Enter a model name.');
    }

    const badTokens = quoteRequest({
      ...validForm(),
      tokens: { input_tokens: '-5', output_tokens: 'abc' },
      toolCalls: [{ name: 'web_search', count: '0' }]
    });
    expect(badTokens.ok).toBe(false);
    if (!badTokens.ok) {
      expect(badTokens.fieldErrors.input_tokens).toBe('Input tokens must be a non-negative whole number.');
      expect(badTokens.fieldErrors.output_tokens).toBe('Output tokens must be a non-negative whole number.');
      expect(badTokens.fieldErrors['toolCalls.0.count']).toBe('Tool calls must be a positive whole number.');
      expect(badTokens.fieldErrors.tokenShares).toBeUndefined();
    }

    const badShares = quoteRequest({ ...validForm(), tokens: { input_tokens: '100', cached_input_tokens: '150' } });
    expect(badShares.ok).toBe(false);
    if (!badShares.ok) {
      expect(badShares.fieldErrors.tokenShares).toBe('Token shares must fit inside the input and output totals.');
    }
  });
});
