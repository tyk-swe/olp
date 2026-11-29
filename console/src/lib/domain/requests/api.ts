import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';

export type RequestSummary = components['schemas']['RequestSummary'];
export type RequestFilters = NonNullable<
  paths['/api/v1/requests']['get']['parameters']['query']
>;

export async function listRequests(
  filters: RequestFilters,
  signal?: AbortSignal
): Promise<CursorPage<RequestSummary>> {
  const { data, error, response } = await apiClient.GET('/api/v1/requests', {
    params: { query: compactQuery(filters) },
    signal
  });
  return unwrapPage({ data, error, response });
}
