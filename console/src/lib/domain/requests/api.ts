import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrapPage, type CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import { queryOptions } from '@tanstack/svelte-query';

export type RequestListItem = components['schemas']['RequestListItem'];
export type RequestFilters = NonNullable<paths['/api/v1/requests']['get']['parameters']['query']>;
export type RequestPollInterval = false | 10_000 | 30_000;

export async function listRequests(
  filters: RequestFilters,
  signal?: AbortSignal
): Promise<CursorPage<RequestListItem>> {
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
  page: (applied: Omit<RequestFilters, 'cursor'>, cursor?: string, refetchInterval: RequestPollInterval = false) =>
    queryOptions({
      queryKey: requestKeys.page(applied, cursor),
      queryFn: ({ signal }) => listRequests({ ...applied, cursor }, signal),
      refetchInterval: cursor ? false : refetchInterval,
      refetchIntervalInBackground: false
    })
};
