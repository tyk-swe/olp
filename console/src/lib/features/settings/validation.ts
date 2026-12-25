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

export type HealthSettingSpec = {
  readonly key: HealthSettingKey;
  readonly field:
    | 'failure_threshold'
    | 'failure_window_seconds'
    | 'circuit_open_seconds'
    | 'rate_limit_cooldown_seconds'
    | 'max_cooldown_seconds'
    | 'credential_cooldown_seconds';
  readonly label: string;
  readonly providerLabel: string;
  readonly defaultValue: number;
  readonly min: number;
  readonly max: number;
  readonly unit: 'failures' | 'seconds';
  readonly help: string;
  readonly providerHelp: string;
};

export const HEALTH_SETTINGS = [
  {
    key: 'health.failure_threshold',
    field: 'failure_threshold',
    label: 'Default circuit failure threshold',
    providerLabel: 'Failure threshold',
    defaultValue: 5,
    min: 1,
    max: 1000,
    unit: 'failures',
    help: 'Consecutive upstream failures within the window that open a provider circuit (1–1000 failures). Applies to providers without an override.',
    providerHelp: 'Consecutive upstream failures within the window required to open the circuit (1–1000 failures).'
  },
  {
    key: 'health.failure_window_seconds',
    field: 'failure_window_seconds',
    label: 'Default failure sliding window',
    providerLabel: 'Failure sliding window',
    defaultValue: 30,
    min: 1,
    max: 3600,
    unit: 'seconds',
    help: 'Sliding window over which upstream failures are counted toward the threshold (1–3600 seconds). Applies to providers without an override.',
    providerHelp: 'Sliding window over which upstream failures are counted (1–3600 seconds).'
  },
  {
    key: 'health.circuit_open_seconds',
    field: 'circuit_open_seconds',
    label: 'Default circuit open duration',
    providerLabel: 'Circuit open duration',
    defaultValue: 30,
    min: 1,
    max: 3600,
    unit: 'seconds',
    help: 'How long an opened circuit stays open before a half-open probe (1–3600 seconds). Also sets the minimum open duration for active probes.',
    providerHelp: 'How long an opened circuit stays open before a half-open probe (1–3600 seconds).'
  },
  {
    key: 'health.rate_limit_cooldown_seconds',
    field: 'rate_limit_cooldown_seconds',
    label: 'Default rate-limit cooldown',
    providerLabel: 'Default rate-limit cooldown',
    defaultValue: 10,
    min: 1,
    max: 3600,
    unit: 'seconds',
    help: 'Slot cooldown applied when an upstream rate limit omits Retry-After (1–3600 seconds). Applies to providers without an override.',
    providerHelp: 'Slot cooldown applied when an upstream rate limit omits Retry-After (1–3600 seconds).'
  },
  {
    key: 'health.max_cooldown_seconds',
    field: 'max_cooldown_seconds',
    label: 'Default maximum cooldown cap',
    providerLabel: 'Maximum cooldown cap',
    defaultValue: 60,
    min: 1,
    max: 3600,
    unit: 'seconds',
    help: 'Upper cap on upstream Retry-After cooldown delays (1–3600 seconds). Applies to providers without an override.',
    providerHelp: 'Upper cap on upstream Retry-After cooldown delays (1–3600 seconds).'
  },
  {
    key: 'health.credential_cooldown_seconds',
    field: 'credential_cooldown_seconds',
    label: 'Default credential cooldown',
    providerLabel: 'Credential cooldown',
    defaultValue: 60,
    min: 1,
    max: 3600,
    unit: 'seconds',
    help: 'How long a refused credential is cooled down across the fleet (1–3600 seconds). Applies to providers without an override.',
    providerHelp: 'How long a refused credential is cooled down across the fleet (1–3600 seconds).'
  }
] as const;

export type HealthSettingKey = (typeof HEALTH_SETTINGS)[number]['key'];

const HEALTH_SETTINGS_BY_KEY: Record<string, HealthSettingSpec> = Object.fromEntries(
  HEALTH_SETTINGS.map((spec) => [spec.key, spec])
);

export function healthSettingSpec(key: string): HealthSettingSpec | undefined {
  return HEALTH_SETTINGS_BY_KEY[key];
}

export function isHealthSettingKey(key: string): key is HealthSettingKey {
  return key in HEALTH_SETTINGS_BY_KEY;
}

export function validateHealthSetting(key: string, value: string): Validation<string, 'value'> {
  const spec = healthSettingSpec(key);
  if (!spec) return { ok: true, value };
  const trimmed = value.trim();
  const parsed = /^\d+$/.test(trimmed) ? Number.parseInt(trimmed, 10) : Number.NaN;
  const valid = Number.isInteger(parsed) && parsed >= spec.min && parsed <= spec.max;
  const unitSuffix = spec.unit === 'seconds' ? ' seconds' : '';
  return validated({ value: valid ? undefined : `Use an integer from ${spec.min} to ${spec.max}${unitSuffix}.` }, () =>
    String(parsed)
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
  'retention.usage_days': 'Keep usage details for',
  ...Object.fromEntries(HEALTH_SETTINGS.map((spec) => [spec.key, spec.label]))
};

export function settingLabel(key: string): string {
  return SETTING_LABELS[key] ?? stateLabel(key).replace(/^\w/, (character) => character.toUpperCase());
}

export function settingHelp(key: string, capabilities: { limitsEnforced: boolean }): string {
  const healthSpec = healthSettingSpec(key);
  if (healthSpec) return healthSpec.help;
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
