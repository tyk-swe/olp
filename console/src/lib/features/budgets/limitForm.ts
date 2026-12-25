import { isPositiveAmount } from '#lib/editing/formats.js';
import { normalizeDecimal, wholeNumber, type FieldErrors } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
type AdmissionLimits = components['schemas']['EndUserLimits'];
type KeyScopedLimits = components['schemas']['KeyScopedLimits'];
export const limitFields = [
  { key: 'requests_per_minute', label: 'Requests per minute', kind: 'numeric', placeholder: 'Unlimited' },
  { key: 'tokens_per_minute', label: 'Tokens per minute', kind: 'numeric', placeholder: 'Unlimited' },
  { key: 'max_concurrency', label: 'Concurrent requests', kind: 'numeric', placeholder: 'Unlimited' },
  { key: 'daily_cost_limit', label: 'Daily budget (USD)', kind: 'decimal', placeholder: 'Unlimited' },
  { key: 'weekly_cost_limit', label: 'Weekly budget (USD)', kind: 'decimal', placeholder: 'Unlimited' },
  { key: 'monthly_cost_limit', label: 'Monthly budget (USD)', kind: 'decimal', placeholder: 'Unlimited' }
] as const;
export const keyScopedLimitFields = [
  ...limitFields,
  { key: 'total_cost_limit', label: 'Total / lifetime budget (USD)', kind: 'decimal', placeholder: 'Unlimited' },
  { key: 'budget_duration', label: 'Budget duration', kind: 'duration', placeholder: 'Lifetime (e.g. 1h, 10d, 30d)' }
] as const;

const BUDGET_DURATION_RE = /^([1-9][0-9]*)(m|h|d|w)$/;
const UNIT_SECONDS: Record<string, number> = { m: 60, h: 3600, d: 86400, w: 604800 };
const MAX_BUDGET_DURATION_SECONDS = 3650 * 86400;

export function isValidBudgetDuration(raw: string): boolean {
  const match = BUDGET_DURATION_RE.exec(raw.trim());
  if (!match) return false;
  const qty = Number(match[1]);
  const unit = UNIT_SECONDS[match[2]];
  if (!Number.isSafeInteger(qty) || !unit) return false;
  const seconds = qty * unit;
  return seconds >= 60 && seconds <= MAX_BUDGET_DURATION_SECONDS;
}

export type LimitKey = (typeof keyScopedLimitFields)[number]['key'];
export type LimitForm = Record<LimitKey | 'cost_basis' | 'enforcement_mode', string>;
export const costBasisLabels: Record<NonNullable<AdmissionLimits['cost_basis']>, string> = {
  cost: 'Provider cost',
  charge: 'Consumer charge'
};
export const enforcementModeLabels: Record<NonNullable<AdmissionLimits['enforcement_mode']>, string> = {
  hard: 'Hard cap (HTTP 429)',
  soft: 'Soft cap (alert only)'
};
export function limitForm(limits?: KeyScopedLimits, defaultBasis: 'cost' | '' = 'cost'): LimitForm {
  return {
    ...Object.fromEntries(keyScopedLimitFields.map(({ key }) => [key, limits?.[key]?.toString() ?? ''])),
    cost_basis: limits?.cost_basis ?? defaultBasis,
    enforcement_mode: limits?.enforcement_mode ?? 'hard'
  } as LimitForm;
}

export function limitsInput(form: LimitForm): AdmissionLimits {
  return {
    ...Object.fromEntries(
      limitFields.map(({ key, kind }) => {
        if (kind === 'numeric') {
          const value = form[key].trim();
          return [key, value ? Number(value) : null];
        }
        return [key, normalizeDecimal(form[key]) || null];
      })
    ),
    ...(form.cost_basis === 'cost' || form.cost_basis === 'charge' ? { cost_basis: form.cost_basis } : {}),
    ...(form.enforcement_mode === 'hard' || form.enforcement_mode === 'soft'
      ? { enforcement_mode: form.enforcement_mode }
      : {})
  };
}

export function keyScopedLimitsInput(form: LimitForm): KeyScopedLimits {
  return {
    ...limitsInput(form),
    total_cost_limit: normalizeDecimal(form.total_cost_limit) || null,
    budget_duration: form.budget_duration.trim() || null
  };
}

function limitError(field: (typeof keyScopedLimitFields)[number], value: string, all: LimitForm) {
  if (!value) return undefined;
  if (field.kind === 'duration') {
    if (!isValidBudgetDuration(value)) {
      return 'Use a positive duration like 1h, 10d, or 30d (units m, h, d, w; between 1m and 3650d).';
    }
    if (!normalizeDecimal(all.total_cost_limit)) {
      return 'Budget duration requires a total / lifetime budget.';
    }
    return undefined;
  }
  if (field.kind === 'decimal') {
    const normalized = normalizeDecimal(value);
    return isPositiveAmount(normalized)
      ? undefined
      : 'Budgets must be positive decimals with at most 12 digits before and after the decimal point.';
  }
  const maximum = field.key === 'tokens_per_minute' ? Number.MAX_SAFE_INTEGER : 2147483647;
  return wholeNumber(
    value,
    { min: 1, max: maximum },
    'Rate and concurrency limits must be positive whole numbers within the supported range.'
  );
}

export function limitErrors(limits: LimitForm, keyScoped = false): FieldErrors<LimitKey> {
  return Object.fromEntries(
    (keyScoped ? keyScopedLimitFields : limitFields).map((field) => [
      field.key,
      limitError(field, limits[field.key].trim(), limits)
    ])
  );
}

export function limitsError(limits: LimitForm, keyScoped = false): string {
  return Object.values(limitErrors(limits, keyScoped)).find(Boolean) ?? '';
}
