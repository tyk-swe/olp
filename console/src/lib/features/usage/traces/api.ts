import type { components } from '#lib/management/schema.js';
import { apiClient } from '#lib/session/client.js';
import { unwrap } from '#lib/management/http.js';
import { queryOptions } from '@tanstack/svelte-query';

export type TraceResponse = components['schemas']['TraceResponse'];
export type TraceSpanItem = components['schemas']['TraceSpanItem'];

export async function getTrace(traceId: string, projectId?: string, signal?: AbortSignal): Promise<TraceResponse> {
  return unwrap(
    await apiClient.GET('/api/v1/traces/{trace_id}', {
      params: { path: { trace_id: traceId }, query: projectId ? { project_id: projectId } : undefined },
      signal
    })
  );
}

export const traceKeys = {
  detail: (traceId: string, projectId?: string) => ['traces', 'detail', traceId, projectId ?? ''] as const
};

export const traceQueries = {
  detail: (traceId: string, projectId?: string) =>
    queryOptions({
      queryKey: traceKeys.detail(traceId, projectId),
      queryFn: ({ signal }) => getTrace(traceId, projectId, signal)
    })
};
