import type { SelfServiceKeysPolicy } from '#lib/domain/projects/api.js';

export type SelfServiceKeysForm = {
  enabled: boolean;
  dailyCostLimit: string;
  weeklyCostLimit: string;
  monthlyCostLimit: string;
  defaultDailyCostLimit: string;
  defaultWeeklyCostLimit: string;
  defaultMonthlyCostLimit: string;
  allowedRoutes: string;
  allowedRouteGroups: string;
  allowAllRoutes: boolean;
  defaultLimitTemplate: string;
  defaultBudgetGroupId: string;
  maxExpiryDays: string;
  maxActiveKeysPerUser: string;
};

export function selfServiceKeysForm(policy?: SelfServiceKeysPolicy | null): SelfServiceKeysForm {
  return {
    enabled: policy?.enabled ?? false,
    dailyCostLimit: policy?.daily_cost_limit ?? '',
    weeklyCostLimit: policy?.weekly_cost_limit ?? '',
    monthlyCostLimit: policy?.monthly_cost_limit ?? '',
    defaultDailyCostLimit: policy?.default_daily_cost_limit ?? '',
    defaultWeeklyCostLimit: policy?.default_weekly_cost_limit ?? '',
    defaultMonthlyCostLimit: policy?.default_monthly_cost_limit ?? '',
    allowedRoutes: (policy?.allowed_routes ?? []).join(', '),
    allowedRouteGroups: (policy?.allowed_route_groups ?? []).join(', '),
    allowAllRoutes: policy?.allow_all_routes ?? false,
    defaultLimitTemplate: policy?.default_limit_template ?? '',
    defaultBudgetGroupId: policy?.default_budget_group_id ?? '',
    maxExpiryDays: policy?.max_expiry_days != null ? String(policy.max_expiry_days) : '',
    maxActiveKeysPerUser: policy?.max_active_keys_per_user != null ? String(policy.max_active_keys_per_user) : ''
  };
}

function splitList(raw: string): string[] {
  return raw
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean);
}

function optionalText(raw: string): string | null {
  const trimmed = raw.trim();
  return trimmed ? trimmed : null;
}

function optionalInt(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const parsed = Number(trimmed);
  return Number.isInteger(parsed) ? parsed : Number.NaN;
}

export function selfServiceKeysInput(form: SelfServiceKeysForm): SelfServiceKeysPolicy {
  return {
    enabled: form.enabled,
    daily_cost_limit: optionalText(form.dailyCostLimit),
    weekly_cost_limit: optionalText(form.weeklyCostLimit),
    monthly_cost_limit: optionalText(form.monthlyCostLimit),
    default_daily_cost_limit: optionalText(form.defaultDailyCostLimit),
    default_weekly_cost_limit: optionalText(form.defaultWeeklyCostLimit),
    default_monthly_cost_limit: optionalText(form.defaultMonthlyCostLimit),
    allowed_routes: splitList(form.allowedRoutes),
    allowed_route_groups: splitList(form.allowedRouteGroups),
    allow_all_routes: form.allowAllRoutes,
    default_limit_template: optionalText(form.defaultLimitTemplate),
    default_budget_group_id: optionalText(form.defaultBudgetGroupId),
    max_expiry_days: optionalInt(form.maxExpiryDays),
    max_active_keys_per_user: optionalInt(form.maxActiveKeysPerUser)
  };
}

function validPositiveMoney(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return true;
  const parsed = Number(trimmed);
  return Number.isFinite(parsed) && parsed > 0;
}

export function selfServiceKeysError(form: SelfServiceKeysForm): string {
  for (const [label, value] of [
    ['Max daily cost limit', form.dailyCostLimit],
    ['Max weekly cost limit', form.weeklyCostLimit],
    ['Max monthly cost limit', form.monthlyCostLimit],
    ['Default daily cost limit', form.defaultDailyCostLimit],
    ['Default weekly cost limit', form.defaultWeeklyCostLimit],
    ['Default monthly cost limit', form.defaultMonthlyCostLimit]
  ] as const) {
    if (!validPositiveMoney(value)) return `${label} must be a positive number.`;
  }
  const expiry = optionalInt(form.maxExpiryDays);
  if (expiry !== null && (!Number.isInteger(expiry) || expiry < 1 || expiry > 3650)) {
    return 'Maximum expiry days must be a whole number between 1 and 3650.';
  }
  const maxKeys = optionalInt(form.maxActiveKeysPerUser);
  if (maxKeys !== null && (!Number.isInteger(maxKeys) || maxKeys < 1 || maxKeys > 1000)) {
    return 'Maximum active keys per user must be a whole number between 1 and 1000.';
  }
  return '';
}
