import { describe, expect, it } from 'vitest';
import { formatReferencePrice, formatReferenceRate } from './referencePrice.js';

describe('formatReferencePrice', () => {
  it('formats input, output, and cached input rates per million tokens', () => {
    expect(
      formatReferencePrice({
        currency: 'USD',
        operation: 'generation',
        input_per_million: '2.5',
        output_per_million: '10',
        cached_input_per_million: '1.25'
      })
    ).toEqual({ summary: '$2.50 / $10.00', cached: 'Cached $1.25', listed: true });
  });

  it('preserves sub-cent precision for low-cost models', () => {
    expect(
      formatReferencePrice({
        currency: 'USD',
        operation: 'generation',
        input_per_million: '0.33',
        output_per_million: '2.75',
        cached_input_per_million: '0.0825'
      })
    ).toEqual({ summary: '$0.33 / $2.75', cached: 'Cached $0.0825', listed: true });
  });

  it('formats embeddings models with only an input rate', () => {
    expect(
      formatReferencePrice({
        currency: 'USD',
        operation: 'embeddings',
        input_per_million: '0.135',
        output_per_million: null,
        cached_input_per_million: null
      })
    ).toEqual({ summary: '$0.135 / —', cached: null, listed: true });
  });

  it('returns Unlisted when reference price is absent or has no token rates', () => {
    expect(formatReferencePrice(null)).toEqual({ summary: 'Unlisted', cached: null, listed: false });
    expect(formatReferencePrice(undefined)).toEqual({ summary: 'Unlisted', cached: null, listed: false });
    expect(
      formatReferencePrice({
        currency: 'USD',
        operation: 'image_generation',
        input_per_million: null,
        output_per_million: null,
        cached_input_per_million: null
      })
    ).toEqual({ summary: 'Unlisted', cached: null, listed: false });
  });

  it('falls back cleanly on non-numeric rate strings', () => {
    expect(formatReferenceRate('custom', 'USD')).toBe('custom USD');
  });
});
