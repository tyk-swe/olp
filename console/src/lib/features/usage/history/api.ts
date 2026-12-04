import type { RequestFilters } from '#lib/domain/requests/api.js';
import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type RequestDetail = components['schemas']['RequestDetailResponse'];
export type RequestAttempt = components['schemas']['AttemptResponse'];

export async function getRequest(
  requestId: string,
  signal?: AbortSignal
): Promise<RequestDetail> {
  const { data, error, response } = await apiClient.GET(
    '/api/v1/requests/{request_id}',
    { params: { path: { request_id: requestId } }, signal }
  );
  return unwrap({ data, error, response });
}

export async function exportRequestsCsv(
  filters: Omit<RequestFilters, 'cursor' | 'limit'>
): Promise<string> {
  return unwrap(
    await apiClient.GET('/api/v1/requests/export.csv', {
      params: { query: compactQuery(filters) },
      parseAs: 'text'
    })
  ) as string;
}
