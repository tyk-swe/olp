import { describe, expect, it } from 'vitest';
import { limitForm } from '#lib/features/budgets/limitForm.js';
import { policyError, policyForm, policyInput } from './policy.js';

const validHashA = 'a'.repeat(64);
const validHashB = 'b'.repeat(64);

describe('end-user policy validation and serialization', () => {
  it('uses canonical end-user hash wording in validation errors without digest jargon', () => {
    const invalid = policyForm();
    invalid.enabled = true;
    invalid.blocked = 'not-a-hash';
    expect(policyError(invalid)).toBe('Enter SHA-256 end-user hashes; look them up in Usage or Requests.');

    const duplicate = policyForm();
    duplicate.enabled = true;
    duplicate.blocked = `${validHashA}\n${validHashA}`;
    expect(policyError(duplicate)).toBe('Each end-user hash can appear only once in each list.');

    const tooMany = policyForm();
    tooMany.enabled = true;
    tooMany.blocked = Array.from({ length: 257 }, (_, i) => i.toString(16).padStart(64, '0')).join('\n');
    expect(policyError(tooMany)).toBe('Use at most 256 overrides and 256 blocked end-user hashes.');
  });

  it('preserves PolicyForm payload serialization', () => {
    const form = policyForm();
    form.enabled = true;
    form.overrides = [{ id: 'row-1', digest: validHashA.toUpperCase(), limits: limitForm(undefined, '') }];
    form.blocked = validHashB.toUpperCase();

    expect(policyError(form)).toBe('');
    expect(policyInput(form)).toEqual({
      defaults: expect.any(Object),
      overrides: { [validHashA]: expect.any(Object) },
      blocked: [validHashB]
    });
  });
});
