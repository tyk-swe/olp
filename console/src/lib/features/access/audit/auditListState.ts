import type { AuditEvent, AuditQuery } from '#lib/features/access/audit/api.js';
import { AUDIT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.svelte.js';
import { buildFilterQuery, timeRangeProblem } from '#lib/listing/filters.js';

const params = {
  action: 'action',
  resourceType: 'resource_type',
  resourceId: 'resource_id',
  actorType: 'actor_type',
  actorUserId: 'actor_user_id',
  actorManagementTokenId: 'actor_management_token_id',
  sourceIp: 'source_ip',
  outcome: 'outcome',
  occurredAfter: 'occurred_after',
  occurredBefore: 'occurred_before'
} as const satisfies Record<string, keyof AuditQuery>;

const timeFields = ['occurredAfter', 'occurredBefore'] as const;

export type AuditForm = Record<keyof typeof params, string>;

export const AUDIT_RANGE_MESSAGE = 'Occurred before must be later than occurred after.';

function auditFilters(state: AuditForm, applied?: AuditQuery): AuditQuery {
  return buildFilterQuery<AuditForm, AuditQuery>(state, params, { limit: AUDIT_PAGE_SIZE, timeFields, applied });
}

export function auditProblem(form: AuditForm, fromUrl = false, applied?: AuditQuery): string | null {
  if (form.outcome && !['success', 'failure'].includes(form.outcome)) return `Unknown audit outcome: ${form.outcome}`;
  if (form.actorType && !['user', 'management_token', 'system'].includes(form.actorType))
    return `Unknown actor type: ${form.actorType}`;
  return timeRangeProblem(
    form.occurredAfter,
    form.occurredBefore,
    ['Occurred after', 'Occurred before'],
    AUDIT_RANGE_MESSAGE,
    fromUrl,
    [applied?.occurred_after, applied?.occurred_before]
  );
}

export const {
  list: auditList,
  search: auditSearch,
  url: auditUrl
} = filteredUrlList<AuditForm, AuditQuery>({
  path: 'audit',
  params,
  timeFields,
  toQuery: auditFilters,
  problem: auditProblem
});

type AuditActor = Pick<AuditEvent, 'actor_type'> &
  Partial<Pick<AuditEvent, 'actor_label' | 'actor_user_id' | 'actor_management_token_id'>>;

/** Names who performed an audited action, keeping token actors distinct from system events. */
export function auditActorLabel(event: AuditActor): string {
  if (event.actor_type === 'system') return 'System';
  if (event.actor_type === 'management_token')
    return `Token · ${event.actor_label ?? event.actor_management_token_id ?? 'unknown'}`;
  return event.actor_label ?? event.actor_user_id ?? 'Unknown user';
}
