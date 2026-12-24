import { describe, expect, it } from 'vitest';
import { readPricingOverrides, serializePricingOverrides } from './pricingOverrides.js';

describe('pricingOverrides helpers', () => {
  it('parses and serializes structured override rows while preserving unknown properties', () => {
    const raw = JSON.stringify([
      {
        provider_kind: 'openai',
        model: 'gpt-4o',
        operation: 'generation',
        currency: 'USD',
        input_per_million: '2.50',
        output_per_million: '10.00',
        cached_input_per_million: '1.25'
      }
    ]);

    const rows = readPricingOverrides(raw);
    expect(rows).not.toBeNull();
    expect(rows).toHaveLength(1);
    expect(rows![0]).toMatchObject({
      provider_kind: 'openai',
      model: 'gpt-4o',
      operation: 'generation',
      currency: 'USD',
      input_per_million: '2.50',
      output_per_million: '10.00',
      extra: { cached_input_per_million: '1.25' }
    });

    const updated = serializePricingOverrides([{ ...rows![0], input_per_million: '3.00' }]);

    expect(JSON.parse(updated)).toEqual([
      {
        cached_input_per_million: '1.25',
        provider_kind: 'openai',
        model: 'gpt-4o',
        operation: 'generation',
        currency: 'USD',
        input_per_million: '3.00',
        output_per_million: '10.00'
      }
    ]);
  });

  it('handles empty text and returns null for non-array JSON', () => {
    expect(readPricingOverrides('')).toEqual([]);
    expect(readPricingOverrides('{"model":"gpt-4o"}')).toBeNull();
  });
});
