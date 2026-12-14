import { INCOMPLETE_DATE_TIME } from '#lib/editing/dateInput.js';
import { validAttributionKey, validAttributionValue } from '#lib/features/access/attribution/policy.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import { normalizeDecimal, isSha256Hex, validated, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import { limitForm, limitsError } from '../limitForm';
import type { IncreaseInput } from './api';

export const budgetWindowLabels: Record<components['schemas']['BudgetWindowKind'], string> = {
  day: 'Day',
  week: 'Week',
  month: 'Month'
};

export type IncreaseDraft = {
  kind: IncreaseInput['target']['kind'];
  resourceId: string;
  route: string;
  digest: string;
  label: string;
  value: string;
  window: IncreaseInput['window'];
  amount: string;
  reason: string;
  expires: string;
};

export type IncreaseField = keyof IncreaseDraft;

export const increaseServerFields: Readonly<Record<string, IncreaseField>> = {
  'target.kind': 'kind',
  'target.id': 'resourceId',
  'target.route': 'route',
  'target.end_user_digest': 'digest',
  window: 'window',
  amount: 'amount',
  reason: 'reason',
  expires_at: 'expires'
};

export function increaseDraft(): IncreaseDraft {
  return {
    kind: 'api_key',
    resourceId: '',
    route: '',
    digest: '',
    label: '',
    value: '',
    window: 'day',
    amount: '',
    reason: '',
    expires: ''
  };
}

function target(draft: IncreaseDraft): IncreaseInput['target'] {
  const { kind } = draft;
  return {
    kind,
    ...(kind === 'installation' ? {} : { id: draft.resourceId.trim() }),
    ...(kind === 'key_route' ? { route: draft.route.trim() } : {}),
    ...(kind === 'key_end_user' || kind === 'project_end_user'
      ? { end_user_digest: draft.digest.trim().toLowerCase() }
      : {}),
    ...(kind === 'attribution' ? { label: draft.label.trim(), value: draft.value.trim() } : {})
  };
}

export function amountError(amount: string) {
  if (!amount) return 'Supply a positive USD amount.';
  return limitsError({ ...limitForm(), daily_cost_limit: amount }) || undefined;
}

export function validateIncrease(
  draft: IncreaseDraft,
  incompleteExpires = false
): Validation<IncreaseInput, IncreaseField> {
  const amount = normalizeDecimal(draft.amount);
  const reason = draft.reason.trim();
  const digest = draft.digest.trim().toLowerCase();
  const needsDigest = draft.kind === 'key_end_user' || draft.kind === 'project_end_user';
  const attribution = draft.kind === 'attribution';
  const expires = draft.expires ? new Date(draft.expires) : null;
  return validated(
    {
      resourceId: draft.kind !== 'installation' && !draft.resourceId.trim() ? 'Choose a budget target.' : undefined,
      route: draft.kind === 'key_route' && !validRouteSlug(draft.route) ? 'Enter a valid route slug.' : undefined,
      label: attribution && !validAttributionKey(draft.label.trim()) ? 'Enter a valid attribution label.' : undefined,
      value: attribution && !validAttributionValue(draft.value.trim()) ? 'Enter a valid attribution value.' : undefined,
      digest: needsDigest && !isSha256Hex(digest) ? 'Enter a 64-character hex end-user digest.' : undefined,
      amount: amountError(amount),
      reason: reason ? undefined : 'Supply a reason.',
      expires: incompleteExpires
        ? INCOMPLETE_DATE_TIME
        : expires && Number.isNaN(expires.getTime())
          ? 'Choose a valid expiry.'
          : undefined
    },
    () => ({ target: target(draft), window: draft.window, amount, reason, expires_at: expires?.toISOString() ?? null })
  );
}
