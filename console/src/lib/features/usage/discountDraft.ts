import { INCOMPLETE_DATE_TIME } from '#lib/editing/dateInput.js';
import { validated, type Validation } from '#lib/editing/validation.js';
import type { DiscountInput } from './discounts';

export type DiscountDraft = {
  providerKind: string;
  vendorId: string;
  providerId: string;
  multiplier: string;
  effectiveAt: string;
};

export type DiscountField = keyof DiscountDraft;

export const discountServerFields: Readonly<Record<string, DiscountField>> = {
  provider_kind: 'providerKind',
  vendor_id: 'vendorId',
  provider_id: 'providerId',
  multiplier: 'multiplier',
  effective_at: 'effectiveAt'
};

export function emptyDiscountDraft(): DiscountDraft {
  return {
    providerKind: '',
    vendorId: '',
    providerId: '',
    multiplier: '',
    effectiveAt: ''
  };
}

export function validateDiscount(
  draft: DiscountDraft,
  incompleteDate: boolean
): Validation<DiscountInput, DiscountField> {
  const multiplier = draft.multiplier.trim();
  return validated(
    {
      providerKind: draft.providerKind ? undefined : 'Choose a provider kind.',
      multiplier: multiplier ? undefined : 'Enter a multiplier.',
      effectiveAt: incompleteDate ? INCOMPLETE_DATE_TIME : undefined
    },
    () => ({
      provider_kind: draft.providerKind as DiscountInput['provider_kind'],
      vendor_id: draft.vendorId || null,
      provider_id: draft.providerId || null,
      multiplier,
      effective_at: draft.effectiveAt
        ? new Date(draft.effectiveAt).toISOString()
        : undefined
    })
  );
}
