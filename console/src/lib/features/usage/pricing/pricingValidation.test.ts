import { describe, expect, it } from 'vitest';
import type { Validation } from '#lib/editing/validation.js';
import { optionalDecimal, toolNameText } from './pricingValidation.js';

function expectInvalid(result: Validation<unknown, never>) {
  expect(result.ok).toBe(false);
  if (!result.ok) expect(result.formError).toBeTruthy();
}

describe('pricing validation input boundaries', () => {
  it.each(['1e5', '.5'])('rejects the nondecimal notation %s', (value) => {
    expectInvalid(optionalDecimal(value));
  });

  it('distinguishes the exact tool-name length boundary', () => {
    expect(toolNameText('a' + 'b'.repeat(63))).toEqual({ ok: true, value: 'a' + 'b'.repeat(63) });
    expectInvalid(toolNameText('a' + 'b'.repeat(64)));
  });
});
