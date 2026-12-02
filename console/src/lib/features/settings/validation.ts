import { validated, type Validation } from '#lib/editing/validation.js';
import { LIMITS_OUTAGE_POLICIES } from '#lib/management/enums.js';

export { LIMITS_OUTAGE_POLICIES };
export type LimitsOutagePolicy = (typeof LIMITS_OUTAGE_POLICIES)[number];

export function isLimitsOutagePolicy(
  value: string
): value is LimitsOutagePolicy {
  return (LIMITS_OUTAGE_POLICIES as readonly string[]).includes(value);
}

/** Retention keys the control API validates as whole days in 1..=3650. */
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
