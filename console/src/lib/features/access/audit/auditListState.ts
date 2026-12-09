import type { AuditEvent, AuditFilters } from '#lib/features/access/audit/api.js';
import { AUDIT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import { filteredUrlList } from '#lib/listing/filteredUrlList.js';
import { preservedTime, rangeProblem, timeProblem, uuidProblem } from '#lib/listing/filters.js';
import type { FilteredListState } from '#lib/listing/pagination.js';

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
export type AuditListState = FilteredListState<AuditForm, AuditQuery>;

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

function auditRangeError(state: AuditForm, applied?: AuditQuery): string | null {
  const query = auditFilters(state, applied);
  return rangeProblem(query.occurred_after, query.occurred_before, AUDIT_RANGE_MESSAGE);
}

export function auditFilters(state: AuditForm, applied?: AuditQuery): AuditQuery {
  return {
    limit: AUDIT_PAGE_SIZE,
    action: state.action.trim() || undefined,
    resource_type: state.resourceType.trim() || undefined,
    resource_id: state.resourceId.trim() || undefined,
    actor_user_id: state.actorUserId.trim() || undefined,
    outcome: state.outcome || undefined,
    occurred_after: preservedTime(state.occurredAfter, applied?.occurred_after),
    occurred_before: preservedTime(state.occurredBefore, applied?.occurred_before)
  };
}

export function auditProblem(form: AuditForm, fromUrl = false, applied?: AuditQuery): string | null {
  const actor = uuidProblem([[form.actorUserId, 'Actor user ID']]);
  if (actor) return actor;
  if (form.outcome && !['success', 'failure'].includes(form.outcome)) return `Unknown audit outcome: ${form.outcome}`;
  return (
    timeProblem(
      [
        [form.occurredAfter, 'Occurred after'],
        [form.occurredBefore, 'Occurred before']
      ],
      fromUrl
    ) ?? auditRangeError(form, applied)
  );
}

const auditUrlList = filteredUrlList<AuditForm, AuditQuery>({
  path: 'audit',
  params,
  timeFields: ['occurredAfter', 'occurredBefore'],
  toQuery: auditFilters,
  problem: auditProblem
});

export const {
  list: auditList,
  readForm: readAuditForm,
  state: auditState,
  search: auditSearch,
  url: auditUrl
} = auditUrlList;

type AuditActor = Pick<AuditEvent, 'actor_type'> &
  Partial<Pick<AuditEvent, 'actor_label' | 'actor_user_id' | 'actor_management_token_id'>>;

/** Names who performed an audited action, keeping token actors distinct from system events. */
export function auditActorLabel(event: AuditActor): string {
  if (event.actor_type === 'system') return 'System';
  if (event.actor_type === 'management_token')
    return `Token · ${event.actor_label ?? event.actor_management_token_id ?? 'unknown'}`;
  return event.actor_label ?? event.actor_user_id ?? 'Unknown user';
}
