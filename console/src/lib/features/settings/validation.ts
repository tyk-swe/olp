import { validated, type Validation } from '#lib/editing/validation.js';
import { stateLabel } from '#lib/format.js';
import { LIMITS_OUTAGE_POLICIES } from '#lib/management/enums.js';

export { LIMITS_OUTAGE_POLICIES };
export type LimitsOutagePolicy = (typeof LIMITS_OUTAGE_POLICIES)[number];

export const LIMITS_OUTAGE_KEY = 'limits.valkey_unavailable';

export function isLimitsOutagePolicy(
  value: string
): value is LimitsOutagePolicy {
  return (LIMITS_OUTAGE_POLICIES as readonly string[]).includes(value);
}

const RETENTION_KEYS = [
  'retention.requests_days',
  'retention.usage_days',
  'retention.audit_days'
] as const;
export const RETENTION_MIN_DAYS = 1;
export const RETENTION_MAX_DAYS = 3650;

export function isRetentionKey(key: string): boolean {
  return (RETENTION_KEYS as readonly string[]).includes(key);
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
  return (
    SETTING_LABELS[key] ??
    stateLabel(key).replace(/^\w/, (character) => character.toUpperCase())
  );
}

export function settingHelp(
  key: string,
  capabilities: { limitsEnforced: boolean; retentionEnforced: boolean }
): string {
  switch (key) {
    case 'trace_url_template':
      return 'Use {trace_id} in the HTTPS link to your trace viewer. Leave this empty to show the ID as text.';
    case 'auth.local_login_enabled':
      return 'Members can sign in with a password set in this console. Keep at least one owner able to sign in before turning this off. Only owners can change it.';
    case 'auth.mfa_required':
      return 'Password sign-ins must also use an authenticator app or security key. Single sign-on follows your identity provider instead. Only owners can change it.';
    case 'budgets.time_zone':
      return 'Daily, weekly and monthly budgets reset at midnight in this zone, for example America/New_York. Changing it never resets current spend.';
    case LIMITS_OUTAGE_KEY:
      return capabilities.limitsEnforced
        ? 'Applies to keys with rate or concurrency limits only. Keys with a budget are always rejected. Gateways pick up a change within 15 seconds.'
        : 'Saved for later. Request limits aren’t enforced on this installation yet.';
  }
  if (isRetentionKey(key))
    return capabilities.retentionEnforced
      ? `Older records are deleted. Hourly totals are always kept. Between ${RETENTION_MIN_DAYS} and ${RETENTION_MAX_DAYS} days.`
      : 'Saved for later. Automatic cleanup isn’t enabled on this installation yet.';
  return '';
}

export function validateTraceURLTemplate(
  value: string
): Validation<string, 'value'> {
  if (!value) return { ok: true, value };
  const placeholder = '{trace_id}';
  const resolved = value.replaceAll(
    placeholder,
    '0123456789abcdef0123456789abcdef'
  );
  const url = URL.canParse(resolved) ? new URL(resolved) : null;
  const valid =
    value.includes(placeholder) &&
    /^https:\/\//i.test(resolved) &&
    url?.protocol === 'https:' &&
    url.hostname &&
    !url.username &&
    !url.password &&
    !/[{}\\\s]/.test(resolved);
  return validated(
    {
      value: valid
        ? undefined
        : 'Use an HTTPS URL with {trace_id}, or leave it empty.'
    },
    () => value
  );
}
