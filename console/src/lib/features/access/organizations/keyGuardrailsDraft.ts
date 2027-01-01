import type { KeyGuardrailsPolicy } from '#lib/domain/organizations/api.js';
import { normalizeDecimal, validated, wholeNumber } from '#lib/editing/validation.js';

export type KeyGuardrailsField =
  | 'daily_cost_limit'
  | 'weekly_cost_limit'
  | 'monthly_cost_limit'
  | 'total_cost_limit'
  | 'default_daily_cost_limit'
  | 'default_weekly_cost_limit'
  | 'default_monthly_cost_limit'
  | 'default_total_cost_limit'
  | 'max_requests_per_minute'
  | 'max_tokens_per_minute'
  | 'max_concurrency'
  | 'max_expiry_days'
  | 'require_expiry'
  | 'max_rotation_interval_days'
  | 'forbid_allow_all_routes'
  | 'required_attribution_keys'
  | 'name_pattern';

export type KeyGuardrailsDraft = {
  daily_cost_limit: string;
  weekly_cost_limit: string;
  monthly_cost_limit: string;
  total_cost_limit: string;
  default_daily_cost_limit: string;
  default_weekly_cost_limit: string;
  default_monthly_cost_limit: string;
  default_total_cost_limit: string;
  max_requests_per_minute: string;
  max_tokens_per_minute: string;
  max_concurrency: string;
  max_expiry_days: string;
  require_expiry: boolean;
  max_rotation_interval_days: string;
  forbid_allow_all_routes: boolean;
  required_attribution_keys: string;
  name_pattern: string;
};

export const keyGuardrailsServerFields: Readonly<Record<string, KeyGuardrailsField>> = {
  daily_cost_limit: 'daily_cost_limit',
  weekly_cost_limit: 'weekly_cost_limit',
  monthly_cost_limit: 'monthly_cost_limit',
  total_cost_limit: 'total_cost_limit',
  default_daily_cost_limit: 'default_daily_cost_limit',
  default_weekly_cost_limit: 'default_weekly_cost_limit',
  default_monthly_cost_limit: 'default_monthly_cost_limit',
  default_total_cost_limit: 'default_total_cost_limit',
  max_requests_per_minute: 'max_requests_per_minute',
  max_tokens_per_minute: 'max_tokens_per_minute',
  max_concurrency: 'max_concurrency',
  max_expiry_days: 'max_expiry_days',
  require_expiry: 'require_expiry',
  max_rotation_interval_days: 'max_rotation_interval_days',
  forbid_allow_all_routes: 'forbid_allow_all_routes',
  required_attribution_keys: 'required_attribution_keys',
  name_pattern: 'name_pattern'
};

export function keyGuardrailsDraft(policy?: KeyGuardrailsPolicy | null): KeyGuardrailsDraft {
  return {
    daily_cost_limit: policy?.daily_cost_limit ?? '',
    weekly_cost_limit: policy?.weekly_cost_limit ?? '',
    monthly_cost_limit: policy?.monthly_cost_limit ?? '',
    total_cost_limit: policy?.total_cost_limit ?? '',
    default_daily_cost_limit: policy?.default_daily_cost_limit ?? '',
    default_weekly_cost_limit: policy?.default_weekly_cost_limit ?? '',
    default_monthly_cost_limit: policy?.default_monthly_cost_limit ?? '',
    default_total_cost_limit: policy?.default_total_cost_limit ?? '',
    max_requests_per_minute: policy?.max_requests_per_minute?.toString() ?? '',
    max_tokens_per_minute: policy?.max_tokens_per_minute?.toString() ?? '',
    max_concurrency: policy?.max_concurrency?.toString() ?? '',
    max_expiry_days: policy?.max_expiry_days?.toString() ?? '',
    require_expiry: policy?.require_expiry ?? false,
    max_rotation_interval_days: policy?.max_rotation_interval_days?.toString() ?? '',
    forbid_allow_all_routes: policy?.forbid_allow_all_routes ?? false,
    required_attribution_keys: (policy?.required_attribution_keys ?? []).join(', '),
    name_pattern: policy?.name_pattern ?? ''
  };
}

function parseAttributionKeys(raw: string): string[] {
  return raw
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean);
}

function optionalInt(raw: string): number | null {
  const trimmed = raw.trim();
  return trimmed ? Number(trimmed) : null;
}

function optionalCost(raw: string): string | null {
  const normalized = normalizeDecimal(raw);
  return normalized ? normalized : null;
}

export function keyGuardrailsPolicy(draft: KeyGuardrailsDraft): KeyGuardrailsPolicy | null {
  const requiredKeys = parseAttributionKeys(draft.required_attribution_keys);
  const namePattern = draft.name_pattern.trim();
  const policy: KeyGuardrailsPolicy = {
    daily_cost_limit: optionalCost(draft.daily_cost_limit),
    weekly_cost_limit: optionalCost(draft.weekly_cost_limit),
    monthly_cost_limit: optionalCost(draft.monthly_cost_limit),
    total_cost_limit: optionalCost(draft.total_cost_limit),
    default_daily_cost_limit: optionalCost(draft.default_daily_cost_limit),
    default_weekly_cost_limit: optionalCost(draft.default_weekly_cost_limit),
    default_monthly_cost_limit: optionalCost(draft.default_monthly_cost_limit),
    default_total_cost_limit: optionalCost(draft.default_total_cost_limit),
    max_requests_per_minute: optionalInt(draft.max_requests_per_minute),
    max_tokens_per_minute: optionalInt(draft.max_tokens_per_minute),
    max_concurrency: optionalInt(draft.max_concurrency),
    max_expiry_days: optionalInt(draft.max_expiry_days),
    require_expiry: draft.require_expiry,
    max_rotation_interval_days: optionalInt(draft.max_rotation_interval_days),
    forbid_allow_all_routes: draft.forbid_allow_all_routes,
    required_attribution_keys: requiredKeys.length ? requiredKeys : undefined,
    name_pattern: namePattern || null
  };

  const hasAny =
    policy.daily_cost_limit !== null ||
    policy.weekly_cost_limit !== null ||
    policy.monthly_cost_limit !== null ||
    policy.total_cost_limit !== null ||
    policy.default_daily_cost_limit !== null ||
    policy.default_weekly_cost_limit !== null ||
    policy.default_monthly_cost_limit !== null ||
    policy.default_total_cost_limit !== null ||
    policy.max_requests_per_minute !== null ||
    policy.max_tokens_per_minute !== null ||
    policy.max_concurrency !== null ||
    policy.max_expiry_days !== null ||
    Boolean(policy.require_expiry) ||
    policy.max_rotation_interval_days !== null ||
    Boolean(policy.forbid_allow_all_routes) ||
    Boolean(policy.required_attribution_keys?.length) ||
    policy.name_pattern !== null;

  return hasAny ? policy : null;
}

const positiveMoneyPattern = /^\d{1,12}(?:\.\d{1,12})?$/;

function checkPositiveCost(raw: string): string | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (!positiveMoneyPattern.test(trimmed) || !/[1-9]/.test(trimmed)) {
    return 'Use a positive decimal amount.';
  }
  return undefined;
}

export function validateKeyGuardrails(draft: KeyGuardrailsDraft) {
  const errors: Partial<Record<KeyGuardrailsField, string>> = {};

  for (const field of [
    'daily_cost_limit',
    'weekly_cost_limit',
    'monthly_cost_limit',
    'total_cost_limit',
    'default_daily_cost_limit',
    'default_weekly_cost_limit',
    'default_monthly_cost_limit',
    'default_total_cost_limit'
  ] as const) {
    const err = checkPositiveCost(draft[field]);
    if (err) errors[field] = err;
  }

  for (const [defField, maxField] of [
    ['default_daily_cost_limit', 'daily_cost_limit'],
    ['default_weekly_cost_limit', 'weekly_cost_limit'],
    ['default_monthly_cost_limit', 'monthly_cost_limit'],
    ['default_total_cost_limit', 'total_cost_limit']
  ] as const) {
    if (!errors[defField] && !errors[maxField] && draft[defField].trim() && draft[maxField].trim()) {
      if (Number(draft[defField].trim()) > Number(draft[maxField].trim())) {
        errors[defField] = 'Default cost limit cannot exceed the maximum cost limit.';
      }
    }
  }

  const rpmErr = draft.max_requests_per_minute.trim()
    ? wholeNumber(
        draft.max_requests_per_minute,
        { min: 1, max: 2147483647 },
        'Use a whole number from 1 to 2147483647.'
      )
    : undefined;
  if (rpmErr) errors.max_requests_per_minute = rpmErr;

  const tpmErr = draft.max_tokens_per_minute.trim()
    ? wholeNumber(
        draft.max_tokens_per_minute,
        { min: 1, max: 9007199254740991 },
        'Use a whole number from 1 to 9007199254740991.'
      )
    : undefined;
  if (tpmErr) errors.max_tokens_per_minute = tpmErr;

  const concErr = draft.max_concurrency.trim()
    ? wholeNumber(draft.max_concurrency, { min: 1, max: 2147483647 }, 'Use a whole number from 1 to 2147483647.')
    : undefined;
  if (concErr) errors.max_concurrency = concErr;

  const expiryErr = draft.max_expiry_days.trim()
    ? wholeNumber(draft.max_expiry_days, { min: 1, max: 3650 }, 'Use a whole number of days from 1 to 3650.')
    : undefined;
  if (expiryErr) errors.max_expiry_days = expiryErr;

  const rotationErr = draft.max_rotation_interval_days.trim()
    ? wholeNumber(draft.max_rotation_interval_days, { min: 1, max: 3650 }, 'Use a whole number of days from 1 to 3650.')
    : undefined;
  if (rotationErr) errors.max_rotation_interval_days = rotationErr;

  const attrKeys = parseAttributionKeys(draft.required_attribution_keys);
  if (attrKeys.length > 8) {
    errors.required_attribution_keys = 'Use at most 8 attribution keys.';
  } else if (new Set(attrKeys).size !== attrKeys.length) {
    errors.required_attribution_keys = 'Remove duplicate attribution keys.';
  }

  const pattern = draft.name_pattern.trim();
  if (pattern.length > 256) {
    errors.name_pattern = 'Use a regular expression of at most 256 characters.';
  }

  return validated(errors, () => keyGuardrailsPolicy(draft));
}

export function hasActiveKeyGuardrails(policy?: KeyGuardrailsPolicy | null): boolean {
  if (!policy) return false;
  return Boolean(
    policy.daily_cost_limit ||
    policy.weekly_cost_limit ||
    policy.monthly_cost_limit ||
    policy.total_cost_limit ||
    policy.default_daily_cost_limit ||
    policy.default_weekly_cost_limit ||
    policy.default_monthly_cost_limit ||
    policy.default_total_cost_limit ||
    policy.max_requests_per_minute ||
    policy.max_tokens_per_minute ||
    policy.max_concurrency ||
    policy.max_expiry_days ||
    policy.require_expiry ||
    policy.max_rotation_interval_days ||
    policy.forbid_allow_all_routes ||
    policy.required_attribution_keys?.length ||
    policy.name_pattern
  );
}
