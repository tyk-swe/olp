import { expect, it } from 'vitest';
import { emptyPriceRow, validateRateCardRevision } from './rateCardDraft.js';

it('requires a provider kind before publishing an explicit price', () => {
  const draft = { markup: '1.25', effectiveAt: '', rows: [] };
  const price = { ...emptyPriceRow(''), model: 'fixture-model', inputPrice: '1.00' };
  expect(validateRateCardRevision({ ...draft, rows: [price] }, false)).toMatchObject({
    ok: false,
    fieldErrors: { 'providerKind-0': 'Choose a provider kind.' }
  });
  expect(validateRateCardRevision(draft, false)).toMatchObject({ ok: true, value: { markup: '1.25' } });
  expect(validateRateCardRevision({ ...draft, rows: [{ ...price, providerKind: 'openai' }] }, false)).toMatchObject({
    ok: true,
    value: { prices: [{ provider_kind: 'openai', model: 'fixture-model', input_per_million: '1.00' }] }
  });
});
