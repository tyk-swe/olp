import { describe, expect, it } from 'vitest';
import type { Validation } from '#lib/editing/validation.js';
import { optionalDecimal, toolNameText } from './pricingValidation.js';

function expectInvalid(result: Validation<unknown, never>) {
  expect(result.ok).toBe(false);
  if (!result.ok) expect(result.formError).toBeTruthy();
}

describe('pricing validation input boundaries', () => {
  it('normalizes leading-dot decimals and rejects scientific notation', () => {
    expect(optionalDecimal('.5')).toEqual({ ok: true, value: '0.5' });
    expectInvalid(optionalDecimal('1e5'));
  });

  it('distinguishes the exact tool-name length boundary', () => {
    expect(toolNameText('a' + 'b'.repeat(63))).toEqual({ ok: true, value: 'a' + 'b'.repeat(63) });
    expectInvalid(toolNameText('a' + 'b'.repeat(64)));
  });
});
