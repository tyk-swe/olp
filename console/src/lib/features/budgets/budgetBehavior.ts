import { isAmount } from '#lib/editing/formats.js';
import { normalizeDecimal, wholeNumber, type FieldErrors } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';

type Limits = components['schemas']['EndUserLimits'];
export type EnforcementMode = NonNullable<Limits['enforcement_mode']>;
export const enforcementModeLabels: Record<EnforcementMode, string> = {
  hard: 'Hard cap (HTTP 429)',
  soft: 'Soft cap (alert only)',
  throttle: 'Throttle (reduced rates)'
};

export const behaviorServerFields = {
  throttle_percent: 'throttle_percent',
  throttle_requests_per_minute: 'throttle_requests_per_minute',
  throttle_tokens_per_minute: 'throttle_tokens_per_minute',
  rollover_overspend: 'rollover_overspend',
  rollover_unused_cap: 'rollover_unused_cap'
} as const;

export type BehaviorField = keyof typeof behaviorServerFields;
export type BehaviorForm = { [K in BehaviorField]: K extends 'rollover_overspend' ? boolean : string };
type BehaviorInput = Pick<Limits, BehaviorField>;

export function behaviorForm(input?: BehaviorInput | null): BehaviorForm {
  return {
    throttle_percent: input?.throttle_percent?.toString() ?? '',
    throttle_requests_per_minute: input?.throttle_requests_per_minute?.toString() ?? '',
    throttle_tokens_per_minute: input?.throttle_tokens_per_minute?.toString() ?? '',
    rollover_overspend: input?.rollover_overspend ?? false,
    rollover_unused_cap: input?.rollover_unused_cap ?? ''
  };
}

/** PATCH requests need explicit nulls to remove a previous fallback or clear throttle mode. */
export function behaviorInput(form: BehaviorForm, mode: string, patch = false): BehaviorInput {
  const rate = (value: string) => (mode === 'throttle' && value.trim() ? Number(value) : null);
  const values = {
    throttle_percent: rate(form.throttle_percent),
    throttle_requests_per_minute: rate(form.throttle_requests_per_minute),
    throttle_tokens_per_minute: rate(form.throttle_tokens_per_minute),
    rollover_overspend: form.rollover_overspend,
    rollover_unused_cap: normalizeDecimal(form.rollover_unused_cap) || null
  };
  return patch
    ? values
    : Object.fromEntries(Object.entries(values).filter(([, value]) => value !== null && value !== false));
}

export function behaviorErrors(
  form: BehaviorForm,
  mode: string,
  { hasBaseRate, recurring }: { hasBaseRate: boolean; recurring: boolean }
): FieldErrors<BehaviorField> {
  const errors: Partial<Record<BehaviorField, string>> = {};
  if (mode === 'throttle') {
    const percent = wholeNumber(form.throttle_percent, { min: 1, max: 99 }, 'Enter a percentage from 1 to 99.');
    if (percent) errors.throttle_percent = percent;
    const requests = form.throttle_requests_per_minute.trim();
    const tokens = form.throttle_tokens_per_minute.trim();
    if (!hasBaseRate && !requests && !tokens) {
      errors.throttle_requests_per_minute = 'Set a fallback request or token rate when no base rate is configured.';
    }
    if (requests) {
      const error = wholeNumber(requests, { min: 1, max: 2147483647 }, 'Enter a whole number from 1 to 2147483647.');
      if (error) errors.throttle_requests_per_minute = error;
    }
    if (tokens) {
      const error = wholeNumber(tokens, { min: 1 }, 'Enter a whole number from 1 to 9007199254740991.');
      if (error) errors.throttle_tokens_per_minute = error;
    }
  }
  const cap = normalizeDecimal(form.rollover_unused_cap);
  if (cap && !isAmount(cap)) {
    errors.rollover_unused_cap = 'Enter a non-negative amount with up to 12 digits before and after the decimal point.';
  } else if (!recurring && (form.rollover_overspend || cap)) {
    errors[form.rollover_overspend ? 'rollover_overspend' : 'rollover_unused_cap'] =
      'Rollover requires a daily, weekly, monthly, or custom-duration budget.';
  }
  return errors;
}
