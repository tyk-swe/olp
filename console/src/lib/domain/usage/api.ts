import type { components, paths } from '#lib/management/schema.js';
import { unwrap } from '#lib/management/http.js';
import { compactQuery } from '#lib/management/query.js';
import { apiClient } from '#lib/session/client.js';

export type UsageFilters = paths['/api/v1/usage/summary']['get']['parameters']['query'];
export type UsagePoint = components['schemas']['UsagePointResponse'];
export type UsageSummary = components['schemas']['UsageSummaryResponse'];

export async function usageActivity(filters: UsageFilters, granularity: 'hour' | 'day', signal: AbortSignal) {
  const query = compactQuery(filters);
  const [summary, series] = await Promise.all([
    apiClient.GET('/api/v1/usage/summary', { params: { query }, signal }),
    apiClient.GET('/api/v1/usage/time-series', { params: { query: { ...query, granularity } }, signal })
  ]);
  return { summary: unwrap(summary), points: unwrap(series).items };
}
