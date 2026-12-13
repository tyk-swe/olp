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

it('reports an invalid container tier and prepares the revision once corrected', () => {
  const price = { ...emptyPriceRow('openai'), model: 'fixture-model', containerFees: [{ tier: '4GB', fee: '0.03' }] };
  const invalid = validateRateCardRevision({ markup: '1.25', effectiveAt: '', rows: [price] }, false);
  expect(invalid).toEqual({
    ok: false,
    fieldErrors: {},
    formError: 'Enter a container memory tier such as 1g, 4g or 16g.'
  });
  expect(
    validateRateCardRevision(
      { markup: '1.25', effectiveAt: '', rows: [{ ...price, containerFees: [{ tier: '4g', fee: '0.03' }] }] },
      false
    )
  ).toMatchObject({
    ok: true,
    value: { markup: '1.25', prices: [{ model: 'fixture-model', container_per_session: { '4g': '0.03' } }] }
  });
});
