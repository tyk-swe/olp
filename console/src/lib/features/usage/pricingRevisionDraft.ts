import { formProblem, type Validation } from '#lib/editing/validation.js';
import { hasChanges } from '#lib/editing/unsavedChanges.js';
import { dateTimeLocalValue } from '#lib/format.js';
import type { PriceDraft } from './pricing';
import {
  emptyPriceFields,
  priceEntryFields,
  type PriceFieldValues
} from './priceEntry';
import { parseEffectiveIso } from './pricingValidation';

export type PricingRevisionFormValues = PriceFieldValues & {
  providerKind: string | null;
  vendorId: string;
  providerId: string;
  model: string;
  operation: string;
  currency: string;
  effectiveAt: string;
};

function priceRevisionDraft(
  values: PricingRevisionFormValues
): Validation<PriceDraft, never> {
  const fields = priceEntryFields(values);
  if (!fields.ok) return fields;
  return {
    ok: true,
    value: {
      provider_kind: values.providerKind as PriceDraft['provider_kind'],
      vendor_id: values.vendorId || null,
      provider_id: values.providerId || null,
      model: values.model.trim(),
      operation: values.operation as PriceDraft['operation'],
      ...fields.value,
      currency: values.currency.trim().toUpperCase()
    }
  };
}

function hasAnyPrice(price: PriceDraft): boolean {
  return Boolean(
    price.input_per_million ||
    price.output_per_million ||
    price.unit_price ||
    price.per_request ||
    price.training_per_million ||
    price.storage_per_gib_day ||
    price.cache_storage_per_million_token_hour ||
    price.container_per_session ||
    price.audio_input_per_million ||
    price.audio_output_per_million ||
    price.image_input_per_million ||
    price.image_output_per_million ||
    price.tool_calls
  );
}

export function preparePricingRevision(
  values: PricingRevisionFormValues
): Validation<{ effectiveAt: string; prices: PriceDraft[] }, never> {
  if (!values.providerKind || !values.model.trim() || !values.operation.trim())
    return formProblem('Provider kind, model, and operation are required.');
  const price = priceRevisionDraft(values);
  if (!price.ok) return price;
  if (!hasAnyPrice(price.value))
    return formProblem('Enter at least one price.');
  const effectiveAt = parseEffectiveIso(values.effectiveAt);
  if (!effectiveAt.ok) return effectiveAt;
  return {
    ok: true,
    value: {
      effectiveAt: effectiveAt.value,
      prices: [price.value]
    }
  };
}

export function pricingFormResets(
  current: PricingRevisionFormValues,
  submitted: PricingRevisionFormValues,
  now: Date
): Partial<PricingRevisionFormValues> {
  const blank: Partial<PricingRevisionFormValues> = {
    ...emptyPriceFields(),
    model: '',
    providerId: '',
    effectiveAt: dateTimeLocalValue(now)
  };
  return Object.fromEntries(
    Object.entries(blank).filter(([key]) => {
      const field = key as keyof PricingRevisionFormValues;
      return !hasChanges(submitted[field], current[field]);
    })
  );
}
