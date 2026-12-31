import type { components, paths } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap, unwrapPage, type CursorPage } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import { queryOptions } from '@tanstack/svelte-query';

export type RequestListItem = components['schemas']['RequestListItem'];
export type RequestFilters = NonNullable<paths['/api/v1/requests']['get']['parameters']['query']>;
export type TraceListItem = components['schemas']['TraceListItem'];
export type TraceListFilters = NonNullable<paths['/api/v1/traces']['get']['parameters']['query']>;
export type SessionSummary = components['schemas']['SessionSummaryResponse'];
export type SessionListFilters = NonNullable<paths['/api/v1/requests/sessions']['get']['parameters']['query']>;
export type SessionSummaryFilters = NonNullable<
  paths['/api/v1/sessions/{session_id}/summary']['get']['parameters']['query']
>;
export type RequestPollInterval = false | 10_000 | 30_000;

export async function listRequests(
  filters: RequestFilters,
  signal?: AbortSignal
): Promise<CursorPage<RequestListItem>> {
  return unwrapPage(await apiClient.GET('/api/v1/requests', { params: { query: compactQuery(filters) }, signal }));
}

export async function listTraces(filters: TraceListFilters, signal?: AbortSignal): Promise<CursorPage<TraceListItem>> {
  return unwrapPage(await apiClient.GET('/api/v1/traces', { params: { query: compactQuery(filters) }, signal }));
}

export async function listRequestSessions(
  filters: SessionListFilters,
  signal?: AbortSignal
): Promise<CursorPage<SessionSummary>> {
  return unwrapPage(
    await apiClient.GET('/api/v1/requests/sessions', { params: { query: compactQuery(filters) }, signal })
  );
}

export async function getSessionSummary(
  sessionId: string,
  filters: SessionSummaryFilters = {},
  signal?: AbortSignal
): Promise<SessionSummary> {
  return unwrap(
    await apiClient.GET('/api/v1/sessions/{session_id}/summary', {
      params: { path: { session_id: sessionId }, query: compactQuery(filters) },
      signal
    })
  );
}

export const requestKeys = {
  page: (applied: Omit<RequestFilters, 'cursor'>, cursor?: string) =>
    ['requests', 'page', applied, cursor ?? 'first'] as const,
  tracesPage: (applied: Omit<TraceListFilters, 'cursor'>, cursor?: string) =>
    ['traces', 'page', applied, cursor ?? 'first'] as const,
  sessionsPage: (applied: Omit<SessionListFilters, 'cursor'>, cursor?: string) =>
    ['request-sessions', 'page', applied, cursor ?? 'first'] as const,
  detail: (id: string) => ['requests', 'detail', id] as const,
  payload: (id: string) => ['requests', 'payload', id] as const,
  overview: () => ['requests', 'overview'] as const,
  sessionSummary: (sessionId: string, filters: SessionSummaryFilters = {}) =>
    ['sessions', 'summary', sessionId, filters] as const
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
    }),
  tracesPage: (
    applied: Omit<TraceListFilters, 'cursor'>,
    cursor?: string,
    refetchInterval: RequestPollInterval = false
  ) =>
    queryOptions({
      queryKey: requestKeys.tracesPage(applied, cursor),
      queryFn: ({ signal }) => listTraces({ ...applied, cursor }, signal),
      refetchInterval: cursor ? false : refetchInterval,
      refetchIntervalInBackground: false
    }),
  sessionsPage: (
    applied: Omit<SessionListFilters, 'cursor'>,
    cursor?: string,
    refetchInterval: RequestPollInterval = false
  ) =>
    queryOptions({
      queryKey: requestKeys.sessionsPage(applied, cursor),
      queryFn: ({ signal }) => listRequestSessions({ ...applied, cursor }, signal),
      refetchInterval: cursor ? false : refetchInterval,
      refetchIntervalInBackground: false
    }),
  sessionSummary: (sessionId: string, filters: SessionSummaryFilters = {}) =>
    queryOptions({
      queryKey: requestKeys.sessionSummary(sessionId, filters),
      queryFn: ({ signal }) => getSessionSummary(sessionId, filters, signal)
    })
};
