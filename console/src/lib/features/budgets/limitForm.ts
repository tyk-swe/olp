import { isPositiveAmount } from '#lib/editing/formats.js';
import { normalizeDecimal, wholeNumber, type FieldErrors } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
type AdmissionLimits = components['schemas']['EndUserLimits'];
export const limitFields = [
  { key: 'requests_per_minute', label: 'Requests per minute', numeric: true },
  { key: 'tokens_per_minute', label: 'Tokens per minute', numeric: true },
  { key: 'max_concurrency', label: 'Concurrent requests', numeric: true },
  { key: 'daily_cost_limit', label: 'Daily budget (USD)', numeric: false },
  { key: 'weekly_cost_limit', label: 'Weekly budget (USD)', numeric: false },
  { key: 'monthly_cost_limit', label: 'Monthly budget (USD)', numeric: false }
] as const;
export type LimitKey = (typeof limitFields)[number]['key'];
export type LimitForm = Record<LimitKey | 'cost_basis' | 'enforcement_mode', string>;
export const costBasisLabels: Record<NonNullable<AdmissionLimits['cost_basis']>, string> = {
  cost: 'Provider cost',
  charge: 'Consumer charge'
};
export const enforcementModeLabels: Record<NonNullable<AdmissionLimits['enforcement_mode']>, string> = {
  hard: 'Hard cap (HTTP 429)',
  soft: 'Soft cap (alert only)'
};
export function limitForm(limits?: AdmissionLimits, defaultBasis: 'cost' | '' = 'cost'): LimitForm {
  return {
    ...Object.fromEntries(limitFields.map(({ key }) => [key, limits?.[key]?.toString() ?? ''])),
    cost_basis: limits?.cost_basis ?? defaultBasis,
    enforcement_mode: limits?.enforcement_mode ?? 'hard'
  } as LimitForm;
}

export function limitsInput(form: LimitForm): AdmissionLimits {
  return {
    ...Object.fromEntries(
      limitFields.map(({ key, numeric }) => {
        const value = numeric ? form[key].trim() : normalizeDecimal(form[key]);
        return [key, value ? (numeric ? Number(value) : value) : null];
      })
    ),
    ...(form.cost_basis === 'cost' || form.cost_basis === 'charge' ? { cost_basis: form.cost_basis } : {}),
    ...(form.enforcement_mode === 'hard' || form.enforcement_mode === 'soft'
      ? { enforcement_mode: form.enforcement_mode }
      : {})
  };
}

function limitError({ key, numeric }: (typeof limitFields)[number], value: string) {
  if (!value) return undefined;
  if (!numeric) {
    const normalized = normalizeDecimal(value);
    return isPositiveAmount(normalized)
      ? undefined
      : 'Budgets must be positive decimals with at most 12 digits before and after the decimal point.';
  }
  const maximum = key === 'tokens_per_minute' ? Number.MAX_SAFE_INTEGER : 2147483647;
  return wholeNumber(
    value,
    { min: 1, max: maximum },
    'Rate and concurrency limits must be positive whole numbers within the supported range.'
  );
}

export function limitErrors(limits: LimitForm): FieldErrors<LimitKey> {
  return Object.fromEntries(limitFields.map((field) => [field.key, limitError(field, limits[field.key].trim())]));
}

export function limitsError(limits: LimitForm): string {
  return Object.values(limitErrors(limits)).find(Boolean) ?? '';
}
