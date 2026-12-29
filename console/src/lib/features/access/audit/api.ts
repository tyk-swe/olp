import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage } from '#lib/management/http.js';
import { AUDIT_PAGE_SIZE, PICKER_PAGE_SIZE } from '#lib/management/pageSizes.js';
import type { CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import type { EntitySourceParams } from '#lib/components/entityOptions.js';
import { paginatedEntityOptions } from '#lib/domain/entityQuery.js';

export type AuditEvent = components['schemas']['AuditEventResponse'];
export type AuditFilters = NonNullable<paths['/api/v1/audit']['get']['parameters']['query']>;
export type AuditQuery = Omit<AuditFilters, 'cursor'>;
export type AuditExportFilters = Omit<AuditFilters, 'cursor' | 'limit'>;
type ManagementToken = components['schemas']['ManagementTokenResponse'];

export async function listAudit(filters: AuditFilters = {}, signal?: AbortSignal): Promise<CursorPage<AuditEvent>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/audit', {
      params: { query: compactQuery({ limit: AUDIT_PAGE_SIZE, ...filters }) },
      signal
    })
  );
}

export async function exportAuditCsv(filters: AuditExportFilters, signal?: AbortSignal): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/audit/export.csv', {
      params: { query: compactQuery(filters) },
      parseAs: 'text',
      signal
    })
  ) as string;
}

export async function exportAuditJsonl(filters: AuditExportFilters, signal?: AbortSignal): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/audit/export.jsonl', {
      params: { query: compactQuery(filters) },
      parseAs: 'text',
      signal
    })
  ) as string;
}

export const managementTokenOptions = (params?: EntitySourceParams) =>
  paginatedEntityOptions(
    {
      queryKey: () => ['management-tokens', 'picker'] as const,
      queryFn: async ({ cursor, signal }) =>
        unwrapPage<ManagementToken>(
          await apiClient.GET('/api/v1/management-tokens', {
            params: { query: { limit: PICKER_PAGE_SIZE, cursor } },
            signal
          })
        ),
      route: 'GET /api/v1/management-tokens',
      format: (token: ManagementToken) => ({
        value: token.id,
        label: token.name,
        detail: token.revoked_at ? `${token.id} · revoked` : token.id
      })
    },
    params
  );

export const auditKeys = {
  page: (applied: AuditQuery, cursor?: string) => ['audit', 'page', applied, cursor ?? 'first'] as const
};
