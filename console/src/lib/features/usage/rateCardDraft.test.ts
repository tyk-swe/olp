import { expect, it } from 'vitest';
import { emptyPriceRow, validateRateCardRevision } from './rateCardDraft';

it('reports an invalid container tier and prepares the revision once corrected', () => {
  const price = {
    ...emptyPriceRow('openai'),
    model: 'fixture-model',
    containerFees: [{ tier: '4GB', fee: '0.03' }]
  };
  const invalid = validateRateCardRevision(
    { markup: '1.25', effectiveAt: '', rows: [price] },
    false
  );
  expect(invalid).toEqual({
    ok: false,
    fieldErrors: {},
    formError: 'Enter a container memory tier such as 1g, 4g or 16g.'
  });
  expect(
    validateRateCardRevision(
      {
        markup: '1.25',
        effectiveAt: '',
        rows: [{ ...price, containerFees: [{ tier: '4g', fee: '0.03' }] }]
      },
      false
    )
  ).toMatchObject({
    ok: true,
    value: {
      markup: '1.25',
      prices: [
        { model: 'fixture-model', container_per_session: { '4g': '0.03' } }
      ]
    }
  });
});
