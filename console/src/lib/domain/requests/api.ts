import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import { queryOptions } from '@tanstack/svelte-query';

export type RequestSummary = components['schemas']['RequestSummary'];
export type RequestFilters = NonNullable<paths['/api/v1/requests']['get']['parameters']['query']>;

export async function listRequests(filters: RequestFilters, signal?: AbortSignal): Promise<CursorPage<RequestSummary>> {
  return unwrapPage(await apiClient.GET('/api/v1/requests', { params: { query: compactQuery(filters) }, signal }));
}

export const requestKeys = {
  page: (applied: Omit<RequestFilters, 'cursor'>, cursor?: string) =>
    ['requests', 'page', applied, cursor ?? 'first'] as const,
  detail: (id: string) => ['requests', 'detail', id] as const,
  overview: () => ['requests', 'overview'] as const
};

export const requestQueries = {
  overview: () =>
    queryOptions({ queryKey: requestKeys.overview(), queryFn: ({ signal }) => listRequests({ limit: 5 }, signal) }),
  page: (applied: Omit<RequestFilters, 'cursor'>, cursor?: string) =>
    queryOptions({
      queryKey: requestKeys.page(applied, cursor),
      queryFn: ({ signal }) => listRequests({ ...applied, cursor }, signal)
    })
};
