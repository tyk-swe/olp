import { validated, type Validation } from '#lib/editing/validation.js';
import { stateLabel } from '#lib/format.js';
import { LIMITS_OUTAGE_POLICIES } from '#lib/management/enums.js';

export { LIMITS_OUTAGE_POLICIES };
export type LimitsOutagePolicy = (typeof LIMITS_OUTAGE_POLICIES)[number];

export const LIMITS_OUTAGE_KEY = 'limits.valkey_unavailable';

export function isLimitsOutagePolicy(value: string): value is LimitsOutagePolicy {
  return (LIMITS_OUTAGE_POLICIES as readonly string[]).includes(value);
}

const RETENTION_KEYS = ['retention.requests_days', 'retention.usage_days', 'retention.audit_days'] as const;
export const RETENTION_MIN_DAYS = 1;
export const RETENTION_MAX_DAYS = 3650;

export function isRetentionKey(key: string): boolean {
  return (RETENTION_KEYS as readonly string[]).includes(key);
}

export const HEALTH_FAILURE_THRESHOLD_MIN = 1;
export const HEALTH_FAILURE_THRESHOLD_MAX = 1000;
export const HEALTH_DURATION_MIN_SECONDS = 1;
export const HEALTH_DURATION_MAX_SECONDS = 3600;

export type HealthSettingKey =
  | 'health.failure_threshold'
  | 'health.failure_window_seconds'
  | 'health.circuit_open_seconds'
  | 'health.rate_limit_cooldown_seconds'
  | 'health.max_cooldown_seconds'
  | 'health.credential_cooldown_seconds';

export type HealthSettingSpec = {
  key: HealthSettingKey;
  policyField:
    | 'failure_threshold'
    | 'failure_window_seconds'
    | 'circuit_open_seconds'
    | 'rate_limit_cooldown_seconds'
    | 'max_cooldown_seconds'
    | 'credential_cooldown_seconds';
  label: string;
  shortLabel: string;
  unit: 'failures' | 'seconds';
  min: number;
  max: number;
  defaultValue: number;
  help: string;
};

export const HEALTH_SETTINGS = [
  {
    key: 'health.failure_threshold',
    policyField: 'failure_threshold',
    label: 'Default circuit failure threshold',
    shortLabel: 'Failure threshold',
    unit: 'failures',
    min: HEALTH_FAILURE_THRESHOLD_MIN,
    max: HEALTH_FAILURE_THRESHOLD_MAX,
    defaultValue: 5,
    help: 'Upstream failures within the sliding window required to open a provider circuit (1–1000, default 5).'
  },
  {
    key: 'health.failure_window_seconds',
    policyField: 'failure_window_seconds',
    label: 'Default failure sliding window',
    shortLabel: 'Failure window',
    unit: 'seconds',
    min: HEALTH_DURATION_MIN_SECONDS,
    max: HEALTH_DURATION_MAX_SECONDS,
    defaultValue: 30,
    help: 'Sliding window over which upstream failures are counted (1–3600 seconds, default 30s).'
  },
  {
    key: 'health.circuit_open_seconds',
    policyField: 'circuit_open_seconds',
    label: 'Default circuit open duration',
    shortLabel: 'Circuit open duration',
    unit: 'seconds',
    min: HEALTH_DURATION_MIN_SECONDS,
    max: HEALTH_DURATION_MAX_SECONDS,
    defaultValue: 30,
    help: 'How long a tripped provider circuit stays open before half-open probing (1–3600 seconds, default 30s).'
  },
  {
    key: 'health.rate_limit_cooldown_seconds',
    policyField: 'rate_limit_cooldown_seconds',
    label: 'Default rate-limit cooldown',
    shortLabel: 'Rate-limit cooldown',
    unit: 'seconds',
    min: HEALTH_DURATION_MIN_SECONDS,
    max: HEALTH_DURATION_MAX_SECONDS,
    defaultValue: 10,
    help: 'Default cooldown for a rate-limited credential slot when no Retry-After header is returned (1–3600 seconds, default 10s).'
  },
  {
    key: 'health.max_cooldown_seconds',
    policyField: 'max_cooldown_seconds',
    label: 'Default maximum cooldown cap',
    shortLabel: 'Maximum cooldown cap',
    unit: 'seconds',
    min: HEALTH_DURATION_MIN_SECONDS,
    max: HEALTH_DURATION_MAX_SECONDS,
    defaultValue: 60,
    help: 'Upper bound on any single rate-limit cooldown duration (1–3600 seconds, default 60s).'
  },
  {
    key: 'health.credential_cooldown_seconds',
    policyField: 'credential_cooldown_seconds',
    label: 'Default credential cooldown',
    shortLabel: 'Credential cooldown',
    unit: 'seconds',
    min: HEALTH_DURATION_MIN_SECONDS,
    max: HEALTH_DURATION_MAX_SECONDS,
    defaultValue: 60,
    help: 'Cooldown applied to a credential after an authentication failure (1–3600 seconds, default 60s).'
  }
] as const satisfies readonly HealthSettingSpec[];

export function healthSettingSpec(key: string): HealthSettingSpec | undefined {
  return HEALTH_SETTINGS.find((item) => item.key === key);
}

export function isHealthSettingKey(key: string): key is HealthSettingKey {
  return healthSettingSpec(key) !== undefined;
}

export function validateHealthSetting(key: string, value: string): Validation<string, 'value'> {
  const spec = healthSettingSpec(key);
  if (!spec) return { ok: true, value };
  const trimmed = value.trim();
  const parsed = /^\d+$/.test(trimmed) ? Number.parseInt(trimmed, 10) : Number.NaN;
  const valid = Number.isInteger(parsed) && parsed >= spec.min && parsed <= spec.max;
  const suffix = spec.unit === 'seconds' ? ' seconds' : '';
  return validated(
    { value: valid ? undefined : `Use an integer from ${spec.min} to ${spec.max}${suffix}.` },
    () => trimmed
  );
}

const SETTING_LABELS: Record<string, string> = {
  trace_url_template: 'Trace URL template',
  'auth.local_login_enabled': 'Email and password sign-in',
  'auth.mfa_required': 'Require two-factor sign-in',
  'budgets.time_zone': 'Budget time zone',
  [LIMITS_OUTAGE_KEY]: 'When rate limits can’t be checked',
  'retention.audit_days': 'Keep audit log for',
  'retention.requests_days': 'Keep request details for',
  'retention.usage_days': 'Keep usage details for'
};

export function settingLabel(key: string): string {
  const health = healthSettingSpec(key);
  if (health) return health.label;
  return SETTING_LABELS[key] ?? stateLabel(key).replace(/^\w/, (character) => character.toUpperCase());
}

export function settingHelp(key: string, capabilities: { limitsEnforced: boolean }): string {
  const health = healthSettingSpec(key);
  if (health) return health.help;
  switch (key) {
    case 'trace_url_template':
      return 'Use {trace_id} in an HTTP/HTTPS URL. Blank shows ID as text.';
    case 'auth.local_login_enabled':
      return 'Keep at least one owner sign-in method active. Owners only.';
    case 'auth.mfa_required':
      return 'Applies to password sign-in only. Owners only.';
    case 'budgets.time_zone':
      return 'Resets budgets at midnight (e.g. America/New_York). Does not reset current spend.';
    case LIMITS_OUTAGE_KEY:
      return capabilities.limitsEnforced
        ? 'Rate and concurrency limits only. Budgeted keys always fail closed. Applies within 15s.'
        : 'Saved only. Limits not enforced yet.';
  }
  if (isRetentionKey(key))
    return capabilities.limitsEnforced
      ? `Deletes older records and keeps hourly totals (${RETENTION_MIN_DAYS}–${RETENTION_MAX_DAYS} days).`
      : 'Saved only. Cleanup not enabled yet.';
  return '';
}

export function validateTraceURLTemplate(value: string): Validation<string, 'value'> {
  if (!value) return { ok: true, value };
  const placeholder = '{trace_id}';
  const resolved = value.replaceAll(placeholder, '0123456789abcdef0123456789abcdef');
  const url = URL.canParse(resolved) ? new URL(resolved) : null;
  const valid =
    value.includes(placeholder) &&
    /^https?:\/\//i.test(resolved) &&
    (url?.protocol === 'https:' || url?.protocol === 'http:') &&
    url.hostname &&
    !url.username &&
    !url.password &&
    !/[\\\s]/.test(resolved) &&
    !/[{}]/.test(resolved.split('?')[0]);
  return validated(
    { value: valid ? undefined : 'Use an HTTP or HTTPS URL with {trace_id}, or leave it empty.' },
    () => value
  );
}
