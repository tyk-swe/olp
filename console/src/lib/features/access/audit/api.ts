import type { AuditQuery } from '#lib/features/access/audit/auditListState.js';
import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage } from '#lib/management/http.js';
import { AUDIT_PAGE_SIZE } from '#lib/management/pageSizes.js';
import type { CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type AuditEvent = components['schemas']['AuditEventResponse'];
export type AuditFilters = NonNullable<paths['/api/v1/audit']['get']['parameters']['query']>;

export async function listAudit(filters: AuditFilters = {}, signal?: AbortSignal): Promise<CursorPage<AuditEvent>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/audit', {
      params: { query: compactQuery({ limit: AUDIT_PAGE_SIZE, ...filters }) },
      signal
    })
  );
}

export const auditKeys = {
  page: (applied: AuditQuery, cursor?: string) => ['audit', 'page', applied, cursor ?? 'first'] as const
};
