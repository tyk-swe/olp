import type { AuditEvent, AuditFilters } from '#lib/features/access/audit/api.js';
import { AUDIT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { buildFilterQuery, timeRangeProblem } from '#lib/listing/filters.js';

export type AuditForm = {
  action: string;
  resourceType: string;
  resourceId: string;
  actorUserId: string;
  outcome: string;
  occurredAfter: string;
  occurredBefore: string;
};

export type AuditQuery = Omit<AuditFilters, 'cursor'>;

const params = {
  action: 'action',
  resourceType: 'resource_type',
  resourceId: 'resource_id',
  actorUserId: 'actor_user_id',
  outcome: 'outcome',
  occurredAfter: 'occurred_after',
  occurredBefore: 'occurred_before'
} as const;

export const AUDIT_RANGE_MESSAGE = 'Occurred before must be later than occurred after.';

export function auditFilters(state: AuditForm, applied?: AuditQuery): AuditQuery {
  return buildFilterQuery<AuditForm, AuditQuery>(state, params, {
    limit: AUDIT_PAGE_SIZE,
    timeFields: ['occurredAfter', 'occurredBefore'],
    applied
  });
}

export function auditProblem(form: AuditForm, fromUrl = false, applied?: AuditQuery): string | null {
  if (form.outcome && !['success', 'failure'].includes(form.outcome)) return `Unknown audit outcome: ${form.outcome}`;
  return timeRangeProblem(
    form.occurredAfter,
    form.occurredBefore,
    ['Occurred after', 'Occurred before'],
    AUDIT_RANGE_MESSAGE,
    fromUrl,
    [applied?.occurred_after, applied?.occurred_before]
  );
}

const auditUrlList = filteredUrlList<AuditForm, AuditQuery>({
  path: 'audit',
  params,
  timeFields: ['occurredAfter', 'occurredBefore'],
  toQuery: auditFilters,
  problem: auditProblem
});

export const { readForm: readAuditForm, search: auditSearch, url: auditUrl } = auditUrlList;

type AuditActor = Pick<AuditEvent, 'actor_type'> &
  Partial<Pick<AuditEvent, 'actor_label' | 'actor_user_id' | 'actor_management_token_id'>>;

/** Names who performed an audited action, keeping token actors distinct from system events. */
export function auditActorLabel(event: AuditActor): string {
  if (event.actor_type === 'system') return 'System';
  if (event.actor_type === 'management_token')
    return `Token · ${event.actor_label ?? event.actor_management_token_id ?? 'unknown'}`;
  return event.actor_label ?? event.actor_user_id ?? 'Unknown user';
}
